package main

import (
	"strings"
	"testing"

	"github.com/alibaba/higress/plugins/wasm-go/pkg/teambilling"
	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm/types"
	"github.com/higress-group/wasm-go/pkg/test"
	"github.com/stretchr/testify/require"
)

const fallbackTestTeam = "9943d4d9-d20b-49db-809d-88586f950fc7"
const fallbackTestConfig = `{"_rules_":[{"_match_route_":["ai-route-deepseek-v4-flash.internal","ai-route-azure-embeddings.internal","ai-route-deepseek-v4-flash-fallback.internal"],"serviceName":"wujieai","apiUrl":"https://gate.wujiebantu.com/wj-open/v2/account/aipc/credit/status","apiTimeout":3000}]}`

func TestRouteAdmissionPreservesRewrittenRoute(t *testing.T) {
	test.RunTest(t, func(t *testing.T) {
		for _, stage := range []string{"headers", "callback"} {
			t.Run(stage, func(t *testing.T) {
				h, status := newRouteBillingHost(t, fallbackTestConfig)
				defer h.Reset()
				require.Equal(t, types.OnPluginStartStatusOK, status)
				require.NoError(t, h.SetRouteName("ai-route-azure-embeddings.internal"))
				require.NoError(t, h.SetProperty([]string{"wasm.providerType"}, []byte("openai")))
				require.NoError(t, h.SetProperty([]string{"clear_route_cache"}, []byte("on")))
				h.CallOnHttpRequestHeaders([][2]string{{":method", "POST"}, {":path", "/openai/v1/embeddings"}, {"request-id", "azure-id"}, {":authority", "azure.test"}, {OriginalAPIKey, "fixture"}, {"X-Wujie-Billing-Version", "2"}, {teamUUIDHeader, fallbackTestTeam}})
				require.Nil(t, h.GetLocalResponse())
				require.Len(t, h.GetHttpCalloutAttributes(), 1)
				if stage == "callback" {
					require.NoError(t, h.SetProperty([]string{"clear_route_cache"}, []byte("on")))
					h.CallOnHttpCall([][2]string{{":status", "200"}}, []byte(`{"receipt":"dc7e6b06-4119-4372-afbd-e617b1078be7","teamId":"57","teamUuid":"`+fallbackTestTeam+`"}`))
					require.Nil(t, h.GetLocalResponse())
				}
				value, err := h.GetProperty([]string{"clear_route_cache"})
				require.NoError(t, err)
				require.Equal(t, "off", string(value), "route-selected provider path must remain cached")
			})
		}
	})
}

func TestLegacyPersonalFallback(t *testing.T) {
	test.RunTest(t, func(t *testing.T) {
		h, status := newRouteBillingHost(t, fallbackTestConfig)
		defer h.Reset()
		require.Equal(t, types.OnPluginStartStatusOK, status)
		require.NoError(t, h.SetRouteName("ai-route-deepseek-v4-flash-fallback.internal"))
		h.CallOnHttpRequestHeaders([][2]string{{":method", "POST"}, {":path", "/v1/chat/completions"}, {":authority", "model.test"}, {OriginalAPIKey, "fixture"}, {"x-higress-fallback-from", "ai-route-deepseek-v4-flash.internal"}})
		require.Nil(t, h.GetLocalResponse(), "an unversioned personal fallback must retain its existing balance check")
		require.Len(t, h.GetHttpCalloutAttributes(), 1)
		require.Contains(t, h.GetHttpCalloutAttributes()[0].Headers, [2]string{":path", "/wj-open/v2/account/aipc/credit/status"})
	})
}

func newRouteBillingHost(t *testing.T, config string) (test.TestHost, types.OnPluginStartStatus) {
	t.Helper()
	// The SDK emulator has no built-in declare_property foreign function.
	declare := func(args []byte) []byte {
		if string(args) != "\x0a\x16wujieModelRouteBilling\x28\x01" {
			t.Errorf("unexpected declare_property arguments %x", args)
		}
		return []byte{0}
	}
	return test.NewTestHostWithForeignFuncs([]byte(config), map[string]func([]byte) []byte{"declare_property": declare})
}

func TestModelFallbackAcrossHttpContexts(t *testing.T) {
	const primary = "ai-route-deepseek-v4-flash.internal"
	const standby = "ai-route-deepseek-v4-flash-fallback.internal"
	const otherTeam = "3493d4d9-d20b-49db-809d-88586f950fc7"
	test.RunTest(t, func(t *testing.T) {
		for _, tc := range []struct {
			name, sourceTeam, version, targetTeam, key, id, origin string
			denyPrimary, rejectTarget                              bool
		}{
			{"legacy personal", "", "", "", "fixture", "req-1", primary, false, false},
			{"standby admission changed ledger", fallbackTestTeam, "2", "", "fixture", "req-1", primary, false, false},
			{"team v2", fallbackTestTeam, "2", "", "fixture", "req-1", primary, false, false},
			{"selector only", fallbackTestTeam, "", "", "fixture", "req-1", strings.TrimSuffix(primary, ".internal"), false, false},
			{"provider removed request ID", fallbackTestTeam, "2", "", "fixture", "", primary, false, false},
			{"changed actor", fallbackTestTeam, "", "", "changed", "req-1", primary, false, true},
			{"changed request", fallbackTestTeam, "", "", "fixture", "req-2", primary, false, true},
			{"changed team", fallbackTestTeam, "", otherTeam, "fixture", "req-1", primary, false, true},
			{"changed origin", fallbackTestTeam, "", "", "fixture", "req-1", standby, false, true},
			{"lost origin", fallbackTestTeam, "", "", "fixture", "req-1", "", false, true},
			{"failed primary admission", fallbackTestTeam, "", "", "fixture", "req-1", primary, true, true},
			{"personal changed to team", "", "", otherTeam, "fixture", "req-1", primary, false, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				headers := [][2]string{{":method", "POST"}, {":path", "/v1/chat/completions"}, {":authority", "model.test"}, {OriginalAPIKey, "fixture"}, {"request-id", "req-1"}}
				if tc.sourceTeam != "" {
					headers = append(headers, [2]string{teamUUIDHeader, tc.sourceTeam})
				}
				if tc.version != "" {
					headers = append(headers, [2]string{"X-Wujie-Billing-Version", tc.version})
				}
				// Use the actual post-admission headers from the source, and carry only the
				// request-lifetime filter state to a fresh host, as recreateStream does.
				redirected, state := func() ([][2]string, []byte) {
					src, status := newRouteBillingHost(t, fallbackTestConfig)
					defer src.Reset()
					require.Equal(t, types.OnPluginStartStatusOK, status)
					require.NoError(t, src.SetRouteName(primary))
					src.CallOnHttpRequestHeaders(headers)
					require.Len(t, src.GetHttpCalloutAttributes(), 1)
					if tc.denyPrimary {
						src.CallOnHttpCall([][2]string{{":status", "403"}}, nil)
						require.NotNil(t, src.GetLocalResponse())
					} else if tc.sourceTeam != "" {
						src.CallOnHttpCall([][2]string{{":status", "200"}}, []byte(`{"receipt":"dc7e6b06-4119-4372-afbd-e617b1078be7","teamId":"57","teamUuid":"`+tc.sourceTeam+`"}`))
						require.Nil(t, src.GetLocalResponse())
						for _, field := range src.GetRequestHeaders() {
							require.False(t, strings.EqualFold(teamUUIDHeader, field[0]))
						}
					} else {
						src.CallOnHttpCall([][2]string{{":status", "200"}}, []byte("true"))
						require.Nil(t, src.GetLocalResponse())
					}
					s, err := src.GetProperty([]string{teambilling.RouteFallbackProperty})
					require.NoError(t, err)
					return append([][2]string(nil), src.GetRequestHeaders()...), append([]byte(nil), s...)
				}()
				filtered := redirected[:0]
				for _, field := range redirected {
					if strings.EqualFold(field[0], OriginalAPIKey) || strings.EqualFold(field[0], "request-id") || strings.EqualFold(field[0], teamUUIDHeader) {
						continue
					}
					filtered = append(filtered, field)
				}
				redirected = append(filtered, [2]string{OriginalAPIKey, tc.key})
				if tc.id != "" {
					redirected = append(redirected, [2]string{"request-id", tc.id})
				}
				if tc.targetTeam != "" {
					redirected = append(redirected, [2]string{teamUUIDHeader, tc.targetTeam})
				}
				if tc.origin != "" {
					redirected = append(redirected, [2]string{"x-higress-fallback-from", tc.origin})
				}
				h, start := newRouteBillingHost(t, fallbackTestConfig)
				defer h.Reset()
				require.Equal(t, types.OnPluginStartStatusOK, start)
				require.NoError(t, h.SetProperty([]string{teambilling.RouteFallbackProperty}, state))
				require.NoError(t, h.SetRouteName(standby))
				h.CallOnHttpRequestHeaders(redirected)
				calls := h.GetHttpCalloutAttributes()
				if tc.rejectTarget {
					require.NotNil(t, h.GetLocalResponse())
					require.EqualValues(t, 503, h.GetLocalResponse().StatusCode)
					require.Empty(t, calls)
					return
				}
				require.Nil(t, h.GetLocalResponse())
				ledgerID, err := h.GetProperty([]string{"wasm.requestId"})
				require.NoError(t, err)
				require.Equal(t, "req-1", string(ledgerID))
				require.Len(t, calls, 1)
				op, err := h.GetProperty([]string{teambilling.OperationProperty})
				require.NoError(t, err)
				if tc.sourceTeam == "" {
					require.Equal(t, teambilling.PersonalOperation, string(op))
					require.Contains(t, calls[0].Headers, [2]string{":path", "/wj-open/v2/account/aipc/credit/status"})
					h.CallOnHttpCall([][2]string{{":status", "200"}}, []byte("false"))
					require.NotNil(t, h.GetLocalResponse())
					require.EqualValues(t, 402, h.GetLocalResponse().StatusCode)
				} else {
					require.Equal(t, "usage", string(op))
					require.Contains(t, calls[0].Headers, [2]string{"X-Wujie-Team-Id", tc.sourceTeam})
					require.Contains(t, calls[0].Headers, [2]string{"X-Wujie-Model-Request-Id", "req-1"})
					require.Contains(t, calls[0].Headers, [2]string{":path", "/wj-open/v2/account/aipc/credit/status"})
					if tc.name == "standby admission changed ledger" {
						h.CallOnHttpCall([][2]string{{":status", "200"}}, []byte(`{"receipt":"dc7e6b06-4119-4372-afbd-e617b1078be7","teamId":"98","teamUuid":"`+tc.sourceTeam+`"}`))
						require.NotNil(t, h.GetLocalResponse())
						require.EqualValues(t, 503, h.GetLocalResponse().StatusCode)
						return
					}
					h.CallOnHttpCall([][2]string{{":status", "200"}}, []byte(`{"receipt":"dc7e6b06-4119-4372-afbd-e617b1078be7","teamId":"57","teamUuid":"`+tc.sourceTeam+`"}`))
					require.Nil(t, h.GetLocalResponse())
					id, err := h.GetProperty([]string{teamIDProperty})
					require.NoError(t, err)
					require.Equal(t, "57", string(id))
				}
			})
		}
	})
}

func TestTeamFallbackRequiresRequestState(t *testing.T) {
	test.RunTest(t, func(t *testing.T) {
		for _, header := range [][2]string{{teamUUIDHeader, fallbackTestTeam}, {"X-Wujie-Billing-Version", "2"}, {fallbackProofHeader, "unknown"}} {
			t.Run(header[0], func(t *testing.T) {
				h, start := newRouteBillingHost(t, fallbackTestConfig)
				defer h.Reset()
				require.Equal(t, types.OnPluginStartStatusOK, start)
				require.NoError(t, h.SetRouteName("ai-route-deepseek-v4-flash-fallback.internal"))
				h.CallOnHttpRequestHeaders([][2]string{{":method", "POST"}, {":path", "/v1/chat/completions"}, {":authority", "model.test"},
					{OriginalAPIKey, "fixture"}, {"x-higress-fallback-from", "ai-route-deepseek-v4-flash.internal"}, header})
				require.NotNil(t, h.GetLocalResponse())
				require.EqualValues(t, 503, h.GetLocalResponse().StatusCode)
				require.Empty(t, h.GetHttpCalloutAttributes())
			})
		}
	})
}
