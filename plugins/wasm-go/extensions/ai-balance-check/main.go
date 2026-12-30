package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/alibaba/higress/plugins/wasm-go/pkg/teambilling"
	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm"
	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm/types"
	"github.com/higress-group/wasm-go/pkg/log"
	"github.com/higress-group/wasm-go/pkg/wrapper"
	"github.com/tidwall/gjson"
)

const (
	defaultAPITimeout int32  = 5000
	OriginalAPIKey    string = "X-Original-Api-Key"
)

const (
	CtxKeyBalanceChecked = "balance_checked"
)

// OpenAIError OpenAI 兼容的错误响应结构
type OpenAIError struct {
	Error struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    string `json:"code"`
	} `json:"error"`
}

type BalanceCheckConfig struct {
	autoAdmission         *BalanceCheckConfig
	routeAdmission        *BalanceCheckConfig
	fallback              *routeFallback
	inheritedStandby      bool
	checkClient           wrapper.HttpClient
	apiUrl                string
	serviceName           string
	apiTimeout            int32
	failMessage           string
	failCode              int32
	teamEndpoint          *url.URL
	teamRouteMode         string
	teamSettlement        string
	teamVersionGuardOnly  bool
	teamPaidPaths         map[string]bool
	teamPaidMethod        string
	unlistedConfig        *BalanceCheckConfig
	teamFallback          string
	teamSigningKey        string
	teamImageBillingModel string
	soulSigningKey        string
}

func main() {}

func init() {
	proxywasm.SetVMContext(&balanceVM{})
}

// Keep legacy policy route-local. Only the environment admission client is inherited.
func parseGlobalConfig(raw gjson.Result, config *BalanceCheckConfig) error {
	if err := parseConfig(raw, config); err != nil {
		return err
	}
	address := raw.Get("teamApiUrl").String()
	if address == "" || raw.Get("teamBilling").Bool() || config.teamRouteMode != "" {
		return nil
	}
	endpoint, err := url.Parse(address)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Path == "" || endpoint.Fragment != "" {
		return fmt.Errorf("teamApiUrl requires an HTTPS admission endpoint")
	}
	if legacy := raw.Get("apiUrl").String(); legacy != "" {
		origin, err := url.Parse(legacy)
		if err != nil || origin.Scheme != endpoint.Scheme || origin.Host != endpoint.Host {
			return fmt.Errorf("teamApiUrl must use the configured balance API origin")
		}
	}
	service := raw.Get("serviceName").String()
	if service == "" {
		return fmt.Errorf("serviceName is required for team admission")
	}
	port := int64(443)
	if endpoint.Port() != "" {
		port, err = strconv.ParseInt(endpoint.Port(), 10, 32)
		if err != nil || port < 1 || port > 65535 {
			return fmt.Errorf("invalid admission port")
		}
	}
	timeout := int32(defaultAPITimeout)
	if v := raw.Get("apiTimeout"); v.Exists() {
		if v.Int() <= 0 || v.Int() > 2147483647 {
			return fmt.Errorf("invalid admission timeout")
		}
		timeout = int32(v.Int())
	}
	config.autoAdmission = &BalanceCheckConfig{
		teamEndpoint: endpoint, teamRouteMode: "compat", apiTimeout: timeout,
		checkClient: wrapper.NewClusterClient(wrapper.DnsCluster{ServiceName: service, Domain: endpoint.Hostname(), Port: port}),
	}
	return nil
}

func parseRuleConfig(raw gjson.Result, global BalanceCheckConfig, config *BalanceCheckConfig) error {
	if err := parseConfig(raw, config); err != nil {
		return err
	}
	config.autoAdmission = global.autoAdmission
	if config.autoAdmission == nil && config.teamEndpoint == nil && !config.teamVersionGuardOnly && config.teamPaidPaths == nil {
		endpoint, err := url.Parse(config.apiUrl)
		if err == nil && endpoint.Scheme == "https" && endpoint.User == nil && endpoint.RequestURI() == "/wj-open/v2/account/aipc/credit/status" && endpoint.Fragment == "" {
			if err := declareRouteFallback(); err != nil {
				return fmt.Errorf("declare request-scoped fallback state: %w", err)
			}
			endpoint.Path = "/wj-open/v2/claw/internal/aipc/teams/billing-admission"
			config.routeAdmission = &BalanceCheckConfig{
				checkClient: config.checkClient, teamEndpoint: endpoint, teamRouteMode: "compat", apiTimeout: config.apiTimeout,
			}
		}
	}
	return nil
}

func parseConfig(json gjson.Result, config *BalanceCheckConfig) error {
	config.soulSigningKey = json.Get("soulSigningKey").String()
	if config.soulSigningKey != "" && (len(config.soulSigningKey) < 32 || json.Get("teamRouteMode").String() != "strict" || json.Get("teamSettlement").String() != "image") {
		return fmt.Errorf("Soul requires a signing key, strict team admission and image settlement")
	}
	config.teamVersionGuardOnly = json.Get("teamVersionGuardOnly").Bool()
	config.teamPaidMethod = json.Get("teamPaidMethod").String()
	if config.teamPaidMethod != "" && (config.teamPaidMethod != http.MethodPost || !json.Get("teamPaidPaths").Exists()) {
		return fmt.Errorf("teamPaidMethod requires POST and teamPaidPaths")
	}
	if config.teamVersionGuardOnly {
		if json.Get("teamRouteMode").String() != "" || json.Get("teamSettlement").String() != "" || json.Get("teamPaidPaths").Exists() {
			return fmt.Errorf("teamVersionGuardOnly must be false on a migrated team route")
		}
		return nil
	}
	if paths := json.Get("teamPaidPaths"); paths.Exists() {
		if !paths.IsArray() || len(paths.Array()) == 0 {
			return fmt.Errorf("teamPaidPaths requires exact paid paths")
		}
		config.teamPaidPaths = make(map[string]bool)
		for _, item := range paths.Array() {
			path := item.String()
			if !strings.HasPrefix(path, "/") {
				return fmt.Errorf("invalid paid path")
			}
			config.teamPaidPaths[path] = true
		}
	}
	if previous := json.Get("teamUnlistedPathConfig"); previous.Exists() {
		if config.teamPaidPaths == nil || !previous.IsObject() || previous.Get("teamPaidPaths").Exists() || previous.Get("teamUnlistedPathConfig").Exists() {
			return fmt.Errorf("teamUnlistedPathConfig must be a flat original policy alongside teamPaidPaths")
		}
		config.unlistedConfig = new(BalanceCheckConfig)
		if err := parseConfig(previous, config.unlistedConfig); err != nil {
			return fmt.Errorf("teamUnlistedPathConfig: %w", err)
		}
	}

	teamBilling := json.Get("teamBilling").Bool()
	config.teamRouteMode = json.Get("teamRouteMode").String()
	config.teamSettlement = json.Get("teamSettlement").String()
	config.teamFallback = json.Get("teamFallback").String()
	if config.teamFallback != "" {
		if (config.teamFallback != "source" && config.teamFallback != "target") || config.teamRouteMode == "" || config.teamSettlement != "usage" {
			return fmt.Errorf("native team fallback requires a migrated usage source or target")
		}
	}
	if signedOperation(config.teamSettlement) || config.teamFallback != "" {
		config.teamSigningKey = os.Getenv("WUJIE_TEAM_SIGNING_KEY")
		if config.teamSigningKey == "" {
			config.teamSigningKey = json.Get("teamSigningKey").String()
		}
		if len(config.teamSigningKey) < 32 {
			return fmt.Errorf("signed operations require a team signing key of at least 32 bytes")
		}
	}
	switch config.teamRouteMode {
	case "":
		if config.teamSettlement != "" {
			return fmt.Errorf("teamSettlement requires a migrated team route")
		}
	case "strict", "compat":
		if !teamBilling {
			return fmt.Errorf("teamRouteMode requires teamBilling")
		}
		switch config.teamSettlement {
		case "usage", "forward", "unavailable":
		case "image":
			config.teamImageBillingModel = json.Get("teamImageBillingModel").String()
			if config.teamImageBillingModel == "" {
				return fmt.Errorf("image settlement requires the route's price catalog model")
			}
		case "search":
			config.teamImageBillingModel = "deepseek-search"
		case "task_create", "task_create_sync", "mirror_create":
		default:
			return fmt.Errorf("migrated team routes require explicit teamSettlement")
		}
	default:
		return fmt.Errorf("invalid teamRouteMode")
	}
	config.apiUrl = json.Get("apiUrl").String()
	if config.apiUrl == "" {
		if teamBilling {
			return fmt.Errorf("the legacy apiUrl is required when team billing is enabled")
		}
		log.Debugf("ai-balance-check: legacy balance check disabled")
		return nil
	}

	config.serviceName = json.Get("serviceName").String()
	if config.serviceName == "" {
		return fmt.Errorf("serviceName is required")
	}

	if json.Get("apiTimeout").Exists() {
		config.apiTimeout = int32(json.Get("apiTimeout").Int())
	} else {
		config.apiTimeout = defaultAPITimeout
	}

	config.failMessage = json.Get("failMessage").String()
	if config.failMessage == "" {
		config.failMessage = "Insufficient balance, please recharge"
	}

	if json.Get("failCode").Exists() {
		config.failCode = int32(json.Get("failCode").Int())
	} else {
		config.failCode = 402 // Default to Payment Required
	}

	// Parse URL to get host and port
	parsedUrl, err := url.Parse(config.apiUrl)
	if err != nil {
		return fmt.Errorf("invalid apiUrl: %v", err)
	}

	actualHost := parsedUrl.Hostname()
	if actualHost == "" {
		return fmt.Errorf("invalid apiUrl: missing hostname")
	}

	port := int64(80)
	if parsedUrl.Scheme == "https" {
		port = 443
	}
	if actualPort := parsedUrl.Port(); actualPort != "" {
		if p, err := strconv.Atoi(actualPort); err == nil {
			port = int64(p)
		}
	}

	if teamBilling {
		endpoint, err := url.Parse(json.Get("teamApiUrl").String())
		if err != nil || endpoint.Host != parsedUrl.Host || endpoint.Scheme != parsedUrl.Scheme || endpoint.Path == "" {
			return fmt.Errorf("teamApiUrl must be an admission URL on the existing balance API origin")
		}
		config.teamEndpoint = endpoint
	}

	// Create HTTP client for balance check API
	config.checkClient = wrapper.NewClusterClient(wrapper.DnsCluster{
		ServiceName: config.serviceName,
		Domain:      actualHost,
		Port:        port,
	})

	log.Infof("ai-balance-check: configured, url=%s, service=%s, timeout=%dms, failMessage=%s",
		config.apiUrl, config.serviceName, config.apiTimeout, config.failMessage)
	return nil
}

func sendErrorResponse(ctx wrapper.HttpContext, config *BalanceCheckConfig, message string) types.Action {
	log.Warnf("ai-balance-check: sending error response: %s", message)

	// 构建 OpenAI 兼容的错误响应
	errorInner := struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    string `json:"code"`
	}{
		Message: message,
		Type:    "insufficient_balance",
		Code:    "insufficient_balance",
	}
	errorResponse := OpenAIError{Error: errorInner}
	jsonData, err := json.Marshal(errorResponse)
	if err != nil {
		log.Errorf("ai-balance-check: failed to marshal error response: %v", err)
		return types.ActionContinue
	}

	_ = proxywasm.SendHttpResponse(
		402,
		[][2]string{{"Content-Type", "application/json"}},
		jsonData,
		-1,
	)
	return types.HeaderStopAllIterationAndWatermark
}

func onHttpRequestHeaders(ctx wrapper.HttpContext, config BalanceCheckConfig) types.Action {
	if config.soulSigningKey != "" {
		method, _ := proxywasm.GetHttpRequestHeader(":method")
		if method == http.MethodPost {
			ctx.BufferRequestBody()
			return types.HeaderStopIteration
		}
		if !verifySoulRequest(&config, nil) {
			return teamAdmissionError(http.StatusForbidden)
		}
	}
	if action := prepareRouteFallback(&config); action != types.ActionContinue {
		return action
	}
	if config.routeAdmission != nil && config.autoAdmission == nil {
		route, _ := proxywasm.GetProperty([]string{"route_name"})
		if string(route) == "wujieai-open-platform" || string(route) == "wujieai-open-task-scheduling" {
			op, err := teambilling.Operation()
			if err != nil {
				return teamAdmissionError(http.StatusServiceUnavailable)
			}
			switch op {
			case teambilling.BusinessTaskOperation:
				ctx.DontReadRequestBody()
				return admitOperation(ctx, config, op)
			case "read", "task_create", "task_create_sync", "forward":
				if err := proxywasm.SetProperty([]string{teambilling.OperationProperty}, []byte("business-task")); err != nil {
					return teamAdmissionError(http.StatusServiceUnavailable)
				}
				ctx.DontReadRequestBody()
				selected, selectorErr := proxywasm.GetHttpRequestHeader(teamUUIDHeader)
				version, versionErr := proxywasm.GetHttpRequestHeader("X-Wujie-Billing-Version")
				if (selectorErr != nil && selectorErr != types.ErrorStatusNotFound) || (versionErr != nil && versionErr != types.ErrorStatusNotFound) {
					return teamAdmissionError(http.StatusServiceUnavailable)
				}
				if versionErr == nil || selectorErr == nil {
					if (versionErr == nil && version != "2") || !canonicalTeamUUID.MatchString(strings.ToLower(selected)) {
						return teamAdmissionError(http.StatusBadRequest)
					}
					// Business creation endpoints authorize the selected team and own the task.
					return types.ActionContinue
				}
				if op == "read" {
					return types.ActionContinue
				}
				ctx.SetContext("legacyModelBalance", true)
				return legacyBalance(ctx, config)
			}
		}
	}
	// Only shared Open Platform submission routes need the task body.
	var op string
	if config.autoAdmission != nil {
		var err error
		op, err = teambilling.Operation()
		if err != nil {
			return teamAdmissionError(http.StatusServiceUnavailable)
		}
		if (op == "task_create" || op == "task_create_sync") && config.teamRouteMode == "" {
			if !ctx.HasRequestBody() || ctx.IsBinaryRequestBody() {
				return teamAdmissionError(http.StatusBadRequest)
			}
			ctx.BufferRequestBody()
			return types.HeaderStopIteration
		}
	}
	ctx.DontReadRequestBody()
	return admitOperation(ctx, config, op)
}

func onTaskBody(ctx wrapper.HttpContext, config BalanceCheckConfig, body []byte) types.Action {
	if config.soulSigningKey != "" {
		if !verifySoulRequest(&config, body) {
			teamAdmissionError(http.StatusForbidden)
			return types.DataStopIterationNoBuffer
		}
		if admitOperation(ctx, config, "") == types.ActionContinue {
			return types.DataContinue
		}
		return types.DataStopIterationAndBuffer
	}
	var task struct {
		CamelCode *int `json:"taskCode"`
		SnakeCode *int `json:"task_code"`
	}
	err := json.Unmarshal(body, &task)
	code := task.CamelCode
	if code == nil {
		code = task.SnakeCode
	}
	if err != nil || code == nil || *code <= 0 || (task.SnakeCode != nil && *task.SnakeCode != *code) {
		teamAdmissionError(http.StatusBadRequest)
		return types.DataStopIterationNoBuffer
	}
	if *code != 2534 && *code != 2535 {
		// Open Platform owns other task types and interprets their original team selector.
		if err := proxywasm.SetProperty([]string{teambilling.OperationProperty}, []byte("business-task")); err != nil {
			teamAdmissionError(http.StatusServiceUnavailable)
			return types.DataStopIterationNoBuffer
		}
		return types.DataContinue
	}
	if admitOperation(ctx, config, "forward") == types.ActionContinue {
		return types.DataContinue
	}
	return types.DataStopIterationAndBuffer
}

func admitOperation(ctx wrapper.HttpContext, config BalanceCheckConfig, operation string) types.Action {
	version, versionErr := proxywasm.GetHttpRequestHeader("X-Wujie-Billing-Version")
	if versionErr != nil && versionErr != types.ErrorStatusNotFound {
		return teamAdmissionError(http.StatusServiceUnavailable)
	}
	marked := versionErr == nil

	if operation == teambilling.BusinessTaskOperation {
		if config.teamRouteMode == "" && config.teamEndpoint == nil && !config.teamVersionGuardOnly && config.teamPaidPaths == nil {
			if marked {
				selected, err := proxywasm.GetHttpRequestHeader(teamUUIDHeader)
				if err != nil && err != types.ErrorStatusNotFound {
					return teamAdmissionError(http.StatusServiceUnavailable)
				}
				if version != "2" || !canonicalTeamUUID.MatchString(strings.ToLower(selected)) {
					return teamAdmissionError(http.StatusBadRequest)
				}
				if apiKey, _ := proxywasm.GetHttpRequestHeader(OriginalAPIKey); apiKey == "" {
					return teamAdmissionError(http.StatusUnauthorized)
				}
			}
			if err := proxywasm.SetProperty([]string{teambilling.OperationProperty}, []byte(operation)); err != nil {
				return teamAdmissionError(http.StatusServiceUnavailable)
			}
			if marked {
				// 开放平台校验团队权限和余额，并按幂等键恢复原任务。
				return types.ActionContinue
			}
		}
		// 无版本头的请求继续使用原有余额检查，显式配置的团队路由沿用原策略。
		operation = "external"
	}

	if config.autoAdmission != nil {
		op := operation
		if config.teamRouteMode != "" || (op == "external" && config.teamEndpoint != nil) {
			// A previously configured strict/signed route keeps its own policy.
			marker := "configured"
			if op == config.teamSettlement && (op == "usage" || op == "image" || op == "search") {
				marker = op
			}
			if err := proxywasm.SetProperty([]string{teambilling.OperationProperty}, []byte(marker)); err != nil {
				return teamAdmissionError(http.StatusServiceUnavailable)
			}
		} else if op == "external" {
			origin, _ := proxywasm.GetHttpRequestHeader("x-higress-fallback-from")
			if teambilling.IsManagedRoute(origin) {
				return teamAdmissionError(http.StatusServiceUnavailable)
			}
			// Business team headers belong to the upstream. Preserve existing business balance checks.
			if config.teamVersionGuardOnly || config.apiUrl == "" {
				return types.ActionContinue
			}
			return legacyBalance(ctx, config)
		} else {
			if marked && version != "2" {
				return teamAdmissionError(http.StatusBadRequest)
			}
			if op == "unclassified" || op == "" {
				return teamAdmissionError(http.StatusServiceUnavailable)
			}
			if err := proxywasm.SetProperty([]string{teambilling.OperationProperty}, []byte(op)); err != nil {
				return teamAdmissionError(http.StatusServiceUnavailable)
			}
			if binding := config.autoAdmission.fallback; binding != nil && binding.TeamID != "" && op != "usage" {
				return teamAdmissionError(http.StatusServiceUnavailable)
			}
			if op == "read" {
				return types.ActionContinue
			}
			config = *config.autoAdmission
			config.teamSettlement = op
			config.teamImageBillingModel = teambilling.PerCallModel(op)
			if op == "image-pro" {
				config.teamSettlement = "image"
			}
		}
	}
	if marked && version != "2" {
		return teamAdmissionError(http.StatusBadRequest)
	}
	if marked && config.teamRouteMode == "" {
		return teamAdmissionError(http.StatusServiceUnavailable)
	}
	if config.teamVersionGuardOnly {
		return types.ActionContinue
	}
	if config.teamPaidPaths != nil {
		raw, err := proxywasm.GetHttpRequestHeader(":path")
		if err != nil || raw == "" {
			return teamAdmissionError(http.StatusServiceUnavailable)
		}
		path, _, _ := strings.Cut(raw, "?")
		paid := config.teamPaidPaths[path]
		if paid && config.teamPaidMethod != "" {
			method, err := proxywasm.GetHttpRequestHeader(":method")
			if err != nil || method == "" {
				return teamAdmissionError(http.StatusServiceUnavailable)
			}
			paid = method == config.teamPaidMethod
		}
		if !paid {
			if marked || config.teamRouteMode == "strict" {
				return teamAdmissionError(http.StatusServiceUnavailable)
			}
			if config.unlistedConfig != nil {
				config = *config.unlistedConfig
			} else {
				// Older prefix configs contain the legacy balance URL but no policy snapshot.
				config.teamEndpoint = nil
			}
			if _, err := proxywasm.GetHttpRequestHeader(teamUUIDHeader); err != types.ErrorStatusNotFound && (err != nil || config.teamEndpoint == nil) {
				return teamAdmissionError(http.StatusServiceUnavailable)
			}
			if proxywasm.SetProperty([]string{"wasm.teamBillingUnlistedPath"}, []byte("1")) != nil {
				return teamAdmissionError(http.StatusServiceUnavailable)
			}
		}
	}
	if config.apiUrl == "" && config.teamEndpoint == nil {
		log.Debugf("ai-balance-check: plugin disabled (no apiUrl)")
		return types.ActionContinue
	}

	// Check if already validated to avoid duplicate checks
	if ctx.GetContext(CtxKeyBalanceChecked) != nil {
		return types.ActionContinue
	}

	if config.teamEndpoint != nil {
		if config.teamSettlement == "unavailable" {
			return teamAdmissionError(http.StatusServiceUnavailable)
		}
		ctx.DisableReroute()
		for _, header := range []string{admittedTeamHeader, admittedTeamUUIDHeader, signatureHeader, timestampHeader} {
			if err := proxywasm.RemoveHttpRequestHeader(header); err != nil && err != types.ErrorStatusNotFound {
				return teamAdmissionError(http.StatusServiceUnavailable)
			}
		}
		proof, _ := proxywasm.GetHttpRequestHeader(fallbackProofHeader)
		if err := proxywasm.RemoveHttpRequestHeader(fallbackProofHeader); err != nil && err != types.ErrorStatusNotFound {
			return teamAdmissionError(http.StatusServiceUnavailable)
		}
		redirectOrigin, _ := proxywasm.GetHttpRequestHeader("x-higress-fallback-from")
		if binding := config.fallback; binding != nil && binding.TeamID != "" {
			return checkTeamAdmission(ctx, config, &binding.TeamUUID)
		}
		if config.teamRouteMode != "" && config.teamFallback != "target" && (proof != "" || redirectOrigin != "") {
			return teamAdmissionError(http.StatusServiceUnavailable)
		}
		if config.teamFallback == "target" {
			team, _ := proxywasm.GetHttpRequestHeader(teamUUIDHeader)
			key, _ := proxywasm.GetHttpRequestHeader(OriginalAPIKey)
			requestID, _ := proxywasm.GetHttpRequestHeader("request-id")
			model, _ := proxywasm.GetHttpRequestHeader("x-higress-llm-model")
			if !validFallbackProof(config.teamSigningKey, requestID, team, key, model, proof) {
				return teamAdmissionError(http.StatusServiceUnavailable)
			}
			return checkTeamAdmission(ctx, config, &team)
		}
		teamUUID, err := proxywasm.GetHttpRequestHeader(teamUUIDHeader)
		switch err {
		case nil:
			return checkTeamAdmission(ctx, config, &teamUUID)
		case types.ErrorStatusNotFound:
			switch config.teamRouteMode {
			case "strict":
				return teamAdmissionError(http.StatusBadRequest)
			case "compat":
				if marked {
					return teamAdmissionError(http.StatusBadRequest)
				}
				return checkTeamAdmission(ctx, config, nil)
			}
		default:
			return teamAdmissionError(http.StatusServiceUnavailable)
		}
	}

	return legacyBalance(ctx, config)
}

func legacyBalance(ctx wrapper.HttpContext, config BalanceCheckConfig) types.Action {
	// Get API key from X-Original-Api-Key header
	apiKey, err := proxywasm.GetHttpRequestHeader(OriginalAPIKey)
	if err != nil {
		log.Errorf("ai-balance-check: failed to get header %s: %v", OriginalAPIKey, err)
		return sendErrorResponse(ctx, &config, config.failMessage)
	}

	if apiKey == "" {
		log.Warnf("ai-balance-check: missing header: %s", OriginalAPIKey)
		return sendErrorResponse(ctx, &config, config.failMessage)
	}

	// Mark as checked to avoid duplicate validation
	ctx.SetContext(CtxKeyBalanceChecked, true)

	// Perform balance check
	return checkBalance(ctx, config, apiKey)
}

func checkBalance(ctx wrapper.HttpContext, config BalanceCheckConfig, apiKey string) types.Action {
	// Parse request path from apiUrl
	parsedUrl, err := url.Parse(config.apiUrl)
	if err != nil {
		log.Errorf("ai-balance-check: failed to parse apiUrl: %v", err)
		return sendErrorResponse(ctx, &config, "Balance check API error")
	}

	requestPath := parsedUrl.Path
	if requestPath == "" {
		requestPath = "/"
	}
	if parsedUrl.RawQuery != "" {
		requestPath += "?" + parsedUrl.RawQuery
	}

	// Make async call to balance check API
	log.Infof("ai-balance-check: checking balance for apiKey")

	headers := [][2]string{{"Authorization", "Bearer " + apiKey}}
	if config.routeAdmission != nil {
		operation, _ := proxywasm.GetProperty([]string{teambilling.OperationProperty})
		if string(operation) == teambilling.PersonalOperation || ctx.GetBoolContext("legacyModelBalance", false) {
			headers = append(headers, [2]string{"X-Wujie-Balance-Scope", "personal"})
		}
	}
	err = config.checkClient.Get(
		requestPath,
		headers,
		func(statusCode int, responseHeaders http.Header, responseBody []byte) {
			handleBalanceCheckResponse(ctx, config, statusCode, responseBody)
		},
		uint32(config.apiTimeout),
	)

	if err != nil {
		log.Errorf("ai-balance-check: failed to dispatch balance check request: %v - PASSING REQUEST DUE TO DISPATCH ERROR", err)
		return types.ActionContinue
	}

	// Pause the request until callback completes
	return types.ActionPause
}

func handleBalanceCheckResponse(ctx wrapper.HttpContext, config BalanceCheckConfig, statusCode int, responseBody []byte) {
	defer func() {
		if r := recover(); r != nil {
			log.Errorf("ai-balance-check: panic in handleBalanceCheckResponse (recovered): %v", r)
			_ = proxywasm.ResumeHttpRequest()
		}
	}()

	log.Infof("ai-balance-check: balance check response status=%d, body=%s", statusCode, string(responseBody))

	// Check HTTP status - 服务异常时记录日志但放行
	if statusCode < 200 || statusCode > 400 {
		log.Errorf("ai-balance-check: balance check API returned error status: %d, body=%s - PASSING REQUEST DUE TO SERVICE ERROR", statusCode, string(responseBody))
		// 服务异常，放行请求
		_ = proxywasm.ResumeHttpRequest()
		return
	}

	// Parse JSON response - API 直接返回 true/false
	var success bool
	if err := json.Unmarshal(responseBody, &success); err != nil {
		log.Errorf("ai-balance-check: failed to parse balance check response: %v, body=%s - PASSING REQUEST DUE TO PARSE ERROR", err, string(responseBody))
		// 解析失败，放行请求
		_ = proxywasm.ResumeHttpRequest()
		return
	}

	// Check balance result
	if !success {
		log.Warnf("ai-balance-check: balance check failed, API returned false - BLOCKING REQUEST")
		message := config.failMessage
		// 构建 OpenAI 兼容的错误响应
		errorInner := struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Code    string `json:"code"`
		}{
			Message: message,
			Type:    "insufficient_balance",
			Code:    "insufficient_balance",
		}
		errorResponse := OpenAIError{Error: errorInner}
		jsonData, err := json.Marshal(errorResponse)
		if err != nil {
			log.Errorf("ai-balance-check: failed to marshal error response: %v", err)
			_ = proxywasm.ResumeHttpRequest()
			return
		}
		_ = proxywasm.SendHttpResponse(
			402,
			[][2]string{{"Content-Type", "application/json"}},
			jsonData,
			-1,
		)
		return
	}

	// Balance check passed, resume the request
	log.Infof("ai-balance-check: balance check passed")
	_ = proxywasm.ResumeHttpRequest()
}
