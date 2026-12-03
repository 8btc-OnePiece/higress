package main

import (
	"encoding/json"
	"testing"

	"github.com/alibaba/higress/plugins/wasm-go/pkg/teambilling"
	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm/proxytest"
	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm/types"
	"github.com/higress-group/wasm-go/pkg/test"
	"github.com/stretchr/testify/require"
)

// Replay both filters across a recreated stream. Only the downstream request
// state crosses hops. Per-hop reporting properties come from the balance Wasm.
func TestGeneratedStandbyBillingChain(t *testing.T) {
	balance := buildBalanceFilter(t)
	const primary = "ai-route-gpt-5.5.internal"
	const standby = "ai-route-gpt-5.5.fallback.internal"
	const balanceCfg = `{"_rules_":[{"_match_route_":["ai-route-gpt-5.5.internal"],"serviceName":"billing","apiUrl":"https://gate.test/wj-open/v2/account/aipc/credit/status"}]}`
	const reportPolicy = `{"reportApiUrl":"https://gate.test/model/usage/report","reportServiceName":"billing"}`
	const routeReport = `{"_rules_":[{"_match_route_":["ai-route-gpt-5.5.internal"],"reportApiUrl":"https://gate.test/model/usage/report","reportServiceName":"billing"}]}`
	const team = "9943d4d9-d20b-49db-809d-88586f950fc7"
	for _, tc := range []struct {
		name string
		cfg  string
		id   int64
	}{
		{"global-personal", reportPolicy, 0}, {"global-team", reportPolicy, 57},
		{"route-personal", routeReport, 0}, {"route-team", routeReport, 57},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headers := [][2]string{{":authority", "model.test"}, {":method", "POST"}, {":path", "/v1/chat/completions"}, {OriginalAPIKey, "fixture"}, {"request-id", "usage-1"}}
			if tc.id != 0 {
				headers = append(headers, [2]string{teamUUIDHeader, team}, [2]string{"X-Wujie-Billing-Version", "2"})
			}
			var state []byte
			for _, route := range []string{primary, standby} {
				props := map[string][]byte{}
				test.RunWasmTestWithPath(t, balance, func(t *testing.T) {
					h, start := test.NewTestHostWithForeignFuncs([]byte(balanceCfg), map[string]func([]byte) []byte{"declare_property": func([]byte) []byte { return []byte{0} }})
					defer h.Reset()
					require.Equal(t, types.OnPluginStartStatusOK, start)
					require.NoError(t, h.SetRouteName(route))
					if route == standby {
						require.NotEmpty(t, state)
						require.NoError(t, h.SetProperty([]string{teambilling.RouteFallbackProperty}, state))
						headers = append(headers, [2]string{"x-higress-fallback-from", primary})
					}
					h.CallOnHttpRequestHeaders(headers)
					calls := h.GetHttpCalloutAttributes()
					require.Len(t, calls, 1)
					if tc.id == 0 {
						require.Contains(t, calls[0].Headers, [2]string{":path", "/wj-open/v2/account/aipc/credit/status"})
						h.CallOnHttpCall([][2]string{{":status", "200"}}, []byte("true"))
					} else {
						require.Contains(t, calls[0].Headers, [2]string{":path", "/wj-open/v2/claw/internal/aipc/teams/billing-admission"})
						require.JSONEq(t, `{"teamUuid":"`+team+`"}`, string(calls[0].Body))
						h.CallOnHttpCall([][2]string{{":status", "200"}}, []byte(`{"teamId":"57","teamUuid":"`+team+`"}`))
					}
					require.Nil(t, h.GetLocalResponse())
					headers = append([][2]string(nil), h.GetRequestHeaders()...)
					for _, k := range []string{teambilling.RouteFallbackProperty, teambilling.OperationProperty, teambilling.AdmissionRequestIDProperty, "wasm.teamId", "wasm.requestId"} {
						v, err := h.GetProperty([]string{k})
						if err == types.ErrorStatusNotFound {
							continue
						}
						require.NoError(t, err)
						props[k] = append([]byte(nil), v...)
					}
					state = props[teambilling.RouteFallbackProperty]
				})
				test.RunTest(t, func(t *testing.T) {
					h, start := test.NewTestHost([]byte(tc.cfg))
					defer h.Reset()
					require.Equal(t, types.OnPluginStartStatusOK, start)
					id := h.InitializeHttpContext()
					require.NoError(t, h.SetRouteName(route))
					for k, v := range props {
						require.NoError(t, h.SetProperty([]string{k}, v))
					}
					require.NoError(t, h.SetProperty([]string{"wasm.providerType"}, []byte("openai")))
					require.NoError(t, h.SetProperty([]string{"wasm.requestModel"}, []byte("gpt-5.5")))
					require.Equal(t, types.ActionContinue, h.CallOnRequestHeaders(id, headers, false))
					code := "200"
					if route == primary {
						code = "503"
					}
					h.CallOnResponseHeaders(id, [][2]string{{":status", code}, {"content-type", "application/json"}}, false)
					h.CallOnResponseBody(id, []byte(`{"model":"gpt-5.5","usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`), true)
					direct := h.GetCalloutAttributesFromContext(id)
					h.CompleteHttpContext(id)
					h.Tick()
					queued := h.GetCalloutAttributesFromContext(proxytest.PluginContextID)
					if route == primary {
						require.Empty(t, direct)
						require.Empty(t, queued)
						return
					}
					path := "/model/usage/report"
					calls := direct
					if tc.id != 0 {
						require.Empty(t, direct)
						calls = queued
						path = teambilling.InternalTeamPath
					} else {
						require.Empty(t, queued)
					}
					require.Len(t, calls, 1)
					first := calls[0]
					require.Contains(t, first.Headers, [2]string{":path", path})
					var body TokenUsageReportRequest
					require.NoError(t, json.Unmarshal(first.Body, &body))
					require.Equal(t, tc.id, body.TeamID)
					require.Equal(t, "fixture", body.UserKey)
					require.Equal(t, "usage-1", body.RequestId)
					require.EqualValues(t, 7, body.TotalToken)
					if tc.id != 0 {
						// Receiver committed the first event but its acknowledgement was lost.
						h.CallOnHttpCallResponse(first.CalloutID, [][2]string{{":status", "503"}}, nil, nil)
						for range 10 {
							h.Tick()
						}
						retry := h.GetCalloutAttributesFromContext(proxytest.PluginContextID)
						require.Len(t, retry, 1)
						require.Equal(t, first.Body, retry[0].Body)
						h.CallOnHttpCallResponse(retry[0].CalloutID, [][2]string{{":status", "200"}}, nil, []byte(`{"data":{"success":true,"duplicate":true,"requestId":"usage-1"}}`))
						for range 60 {
							h.Tick()
						}
						require.Empty(t, h.GetCalloutAttributesFromContext(proxytest.PluginContextID))
					}
				})
			}
		})
	}
}
