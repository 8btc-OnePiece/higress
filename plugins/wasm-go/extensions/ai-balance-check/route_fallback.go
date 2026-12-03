package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/alibaba/higress/plugins/wasm-go/pkg/teambilling"
	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm"
	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm/types"
)

func declareRouteFallback() error {
	// Envoy DeclarePropertyArguments: name (field 1), DownstreamRequest lifespan
	// (field 5). The default FilterChain lifespan ends at recreateStream().
	args := append([]byte{0x0a, byte(len(teambilling.RouteFallbackProperty))}, teambilling.RouteFallbackProperty...)
	_, err := proxywasm.CallForeignFunction("declare_property", append(args, 0x28, 0x01))
	// Envoy returns BadArgument when another rule on this root already declared the name.
	if err == types.ErrorStatusBadArgument {
		return nil
	}
	return err
}

// Only the downstream request owns this state. Never copy it into provider headers.
type routeFallback struct {
	Route     string
	KeyHash   string
	RequestID string
	Personal  bool
	TeamUUID  string
	TeamID    string
}

func (binding *routeFallback) save() bool {
	data, err := json.Marshal(binding)
	return err == nil && proxywasm.SetProperty([]string{teambilling.RouteFallbackProperty}, data) == nil
}

func prepareRouteFallback(config *BalanceCheckConfig) types.Action {
	state, err := proxywasm.GetProperty([]string{teambilling.RouteFallbackProperty})
	if err != nil && err != types.ErrorStatusNotFound {
		return teamAdmissionError(http.StatusServiceUnavailable)
	}
	route, _ := proxywasm.GetProperty([]string{"route_name"})
	if config.routeAdmission == nil || !teambilling.IsManagedRoute(string(route)) {
		if len(state) != 0 {
			return teamAdmissionError(http.StatusServiceUnavailable)
		}
		return types.ActionContinue
	}

	version, vErr := proxywasm.GetHttpRequestHeader("X-Wujie-Billing-Version")
	team, tErr := proxywasm.GetHttpRequestHeader(teamUUIDHeader)
	from, fErr := proxywasm.GetHttpRequestHeader("x-higress-fallback-from")
	_, proofErr := proxywasm.GetHttpRequestHeader(fallbackProofHeader)
	if (vErr != nil && vErr != types.ErrorStatusNotFound) || (tErr != nil && tErr != types.ErrorStatusNotFound) ||
		(fErr != nil && fErr != types.ErrorStatusNotFound) || proofErr != types.ErrorStatusNotFound {
		return teamAdmissionError(http.StatusServiceUnavailable)
	}
	key, _ := proxywasm.GetHttpRequestHeader(OriginalAPIKey)
	suppliedID, _ := proxywasm.GetHttpRequestHeader("request-id")
	suppliedID = teambilling.NormalizeRequestID(suppliedID)
	id := teambilling.RequestID()
	digest := sha256.Sum256([]byte(key))
	binding := routeFallback{Route: string(route), KeyHash: hex.EncodeToString(digest[:]), RequestID: id, Personal: vErr != nil && tErr != nil}
	if config.inheritedStandby && len(state) == 0 {
		return teamAdmissionError(http.StatusServiceUnavailable)
	}
	if len(state) != 0 {
		var prior routeFallback
		if json.Unmarshal(state, &prior) != nil || from == "" ||
			(config.inheritedStandby && strings.TrimSuffix(string(route), ".fallback.internal")+".internal" != prior.Route) ||
			strings.TrimSuffix(from, ".internal") != strings.TrimSuffix(prior.Route, ".internal") ||
			key == "" || prior.KeyHash != binding.KeyHash || (suppliedID != "" && prior.RequestID != suppliedID) {
			return teamAdmissionError(http.StatusServiceUnavailable)
		}
		// The request-id filter strips the header for AI providers. Retain the
		// original ledger ID internally if the redirected headers no longer carry it.
		if prior.RequestID != "" {
			binding.RequestID = prior.RequestID
			if proxywasm.SetProperty([]string{"wasm.requestId"}, []byte(prior.RequestID)) != nil {
				return teamAdmissionError(http.StatusServiceUnavailable)
			}
		}
		if prior.Personal {
			if !binding.Personal {
				return teamAdmissionError(http.StatusServiceUnavailable)
			}
		} else {
			if prior.TeamID == "" || !canonicalTeamUUID.MatchString(prior.TeamUUID) ||
				(vErr == nil && version != "2") || (tErr == nil && !strings.EqualFold(team, prior.TeamUUID)) {
				return teamAdmissionError(http.StatusServiceUnavailable)
			}
			binding.Personal, binding.TeamUUID, binding.TeamID = false, prior.TeamUUID, prior.TeamID
		}
	} else if fErr == nil && !binding.Personal {
		// A client-visible origin alone cannot authenticate a selected team.
		return teamAdmissionError(http.StatusServiceUnavailable)
	}
	// Until this hop grants admission, a redirect from a local denial must not
	// reuse an earlier success. Retain the prior ID locally to check the callback.
	pending := binding
	pending.TeamID = ""
	if !pending.save() {
		return teamAdmissionError(http.StatusServiceUnavailable)
	}
	if binding.Personal {
		if proxywasm.SetProperty([]string{teambilling.OperationProperty}, []byte(teambilling.PersonalOperation)) != nil {
			return teamAdmissionError(http.StatusServiceUnavailable)
		}
	} else {
		admission := *config.routeAdmission
		admission.fallback = &binding
		config.autoAdmission = &admission
	}
	return types.ActionContinue
}
