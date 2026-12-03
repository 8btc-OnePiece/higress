package main

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/alibaba/higress/plugins/wasm-go/pkg/teambilling"
	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm"
	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm/types"
	"github.com/higress-group/wasm-go/pkg/matcher"
	"github.com/higress-group/wasm-go/pkg/wrapper"
	"github.com/tidwall/gjson"
)

type reportVM struct{ types.DefaultVMContext }
type reportRoot struct {
	*wrapper.CommonPluginCtx[TokenUsageReportConfig]
	rules  teambilling.StandbyRules[TokenUsageReportConfig]
	global *TokenUsageReportConfig
}

func (reportVM) NewPluginContext(id uint32) types.PluginContext {
	root := &reportRoot{}
	vm := wrapper.NewCommonVmCtx("ai-token-report",
		wrapper.PrePluginStartOrReload[TokenUsageReportConfig](prepareTeamDelivery),
		wrapper.ParseOverrideConfig(func(raw gjson.Result, cfg *TokenUsageReportConfig) error {
			if err := parseGlobalConfig(raw, cfg); err != nil {
				return err
			}
			root.global = cfg
			return nil
		}, func(raw gjson.Result, global TokenUsageReportConfig, cfg *TokenUsageReportConfig) error {
			if err := parseRuleConfig(raw, global, cfg); err != nil {
				return err
			}
			standby := *cfg
			standby.inheritedStandby = true
			root.rules.Add(raw, *cfg, &standby)
			return nil
		}),
		wrapper.ProcessRequestHeaders(onHttpRequestHeaders),
		wrapper.ProcessStreamDone(onStreamDone),
		wrapper.ProcessRequestBody(onHttpRequestBody),
		wrapper.ProcessResponseHeaders(onHttpResponseHeaders),
		wrapper.ProcessStreamingResponseBody(onHttpStreamingBody),
		wrapper.ProcessResponseBody(onHttpResponseBody),
	)
	root.CommonPluginCtx = vm.NewPluginContext(id).(*wrapper.CommonPluginCtx[TokenUsageReportConfig])
	return root
}

func (root *reportRoot) OnPluginStart(size int) (status types.OnPluginStartStatus) {
	previous := root.RuleMatcher
	root.RuleMatcher = matcher.RuleMatcher[TokenUsageReportConfig]{}
	root.global = nil
	defer func() {
		root.rules = teambilling.StandbyRules[TokenUsageReportConfig]{}
		if status != types.OnPluginStartStatusOK {
			root.RuleMatcher = previous
		}
	}()
	if status = root.CommonPluginCtx.OnPluginStart(size); status != types.OnPluginStartStatusOK {
		return status
	}
	var guard *TokenUsageReportConfig
	if root.global == nil {
		guard = &TokenUsageReportConfig{standbyGuardOnly: true}
	}
	raw, policies, err := root.rules.Build(root.global != nil, guard)
	if err != nil {
		return types.OnPluginStartStatusFailed
	}
	if !raw.Exists() {
		return status
	}
	i := 0
	var expanded matcher.RuleMatcher[TokenUsageReportConfig]
	err = expanded.ParseRuleConfig(root, raw, func(_ gjson.Result, cfg *TokenUsageReportConfig) error {
		*cfg = *root.global
		return nil
	}, func(_ gjson.Result, _ TokenUsageReportConfig, cfg *TokenUsageReportConfig) error {
		*cfg = policies[i]
		i++
		return nil
	})
	if err != nil {
		return types.OnPluginStartStatusFailed
	}
	root.RuleMatcher = expanded
	return types.OnPluginStartStatusOK
}

// Balance writes this state on the current hop after validating the original
// caller and route. Only such a hop may use a generated reporting policy.
func checkStandbyReporting(ctx wrapper.HttpContext, cfg TokenUsageReportConfig) types.Action {
	routeBytes, routeErr := proxywasm.GetProperty([]string{"route_name"})
	route := string(routeBytes)
	generated := teambilling.IsManagedRoute(route) && strings.HasSuffix(route, ".fallback.internal")
	if cfg.standbyGuardOnly {
		if generated || routeErr != nil && routeErr != types.ErrorStatusNotFound {
			return rejectTeamUsage(http.StatusServiceUnavailable)
		}
		ctx.SetContext(CtxSkipPlugin, true)
		ctx.DontReadRequestBody()
		ctx.DontReadResponseBody()
		return types.ActionContinue
	}
	if !generated {
		if cfg.inheritedStandby {
			return rejectTeamUsage(http.StatusServiceUnavailable)
		}
		return types.ActionContinue
	}
	data, err := proxywasm.GetProperty([]string{teambilling.RouteFallbackProperty})
	if err == types.ErrorStatusNotFound && !cfg.inheritedStandby {
		return types.ActionContinue // Legacy explicitly configured routes keep their own admission checks.
	}
	var binding struct {
		Route, TeamID, RequestID string
		Personal                 bool
	}
	if err != nil || json.Unmarshal(data, &binding) != nil || binding.Route != route || binding.RequestID == "" || cfg.disableOpenaiUsage || getProviderType() == "" {
		return rejectTeamUsage(http.StatusServiceUnavailable)
	}
	op, _ := proxywasm.GetProperty([]string{teambilling.OperationProperty})
	team, teamErr := proxywasm.GetProperty([]string{"wasm.teamId"})
	if binding.Personal {
		identity := readUsageIdentity()
		if string(op) != teambilling.PersonalOperation || teamErr != types.ErrorStatusNotFound || binding.TeamID != "" || cfg.requireTeamID || cfg.reportClient == nil || identity.userKey == "" {
			return rejectTeamUsage(http.StatusServiceUnavailable)
		}
		identity.requestID = binding.RequestID
		ctx.SetContext("billingIdentity", identity)
	} else {
		boundID, idErr := proxywasm.GetProperty([]string{teambilling.AdmissionRequestIDProperty})
		if string(op) != "usage" || teamErr != nil || binding.TeamID == "" || string(team) != binding.TeamID || idErr != nil || string(boundID) != binding.RequestID {
			return rejectTeamUsage(http.StatusServiceUnavailable)
		}
	}
	return types.ActionContinue
}
