package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/alibaba/higress/plugins/wasm-go/pkg/teambilling"
	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm/proxytest"
	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm/types"
	"github.com/higress-group/wasm-go/pkg/test"
	"github.com/stretchr/testify/require"
)

func TestStandbyReportingPolicy(t *testing.T) {
	const primary = "ai-route-model.internal"
	const standby = "ai-route-model.fallback.internal"
	const primaryRule = `{"_match_route_":["ai-route-model.internal"],"reportApiUrl":"https://main.test/main","reportServiceName":"main","teamReportService":"main-team.dns","reportTimeout":4100,"source":{"headerName":"x-source","allowedValues":["desktop"]}}`
	const ownRule = `{"_match_route_":["ai-route-model.fallback.internal"],"reportApiUrl":"https://backup.test/own","reportServiceName":"backup","teamReportService":"backup-team.dns","source":{"headerName":"x-source","allowedValues":["cli"],"fallbackValue":"backup"}}`
	const disabledRule = `{"_match_route_":["ai-route-model.fallback.internal"],"reportApiUrl":"https://backup.test/own","disableOpenaiUsage":true}`
	const global = `"reportApiUrl":"https://global.test/global","reportServiceName":"global",`
	test.RunTest(t, func(t *testing.T) {
		for _, tc := range []struct {
			name, defaults, rules, service, path, source string
			reject                                       bool
		}{
			{"route only", "", primaryRule, "main", "/main", "desktop", false},
			{"primary overrides global", global, primaryRule, "main", "/main", "desktop", false},
			{"explicit standby wins", global, primaryRule + "," + ownRule, "backup", "/own", "backup", false},
			{"disabled standby wins", "", primaryRule + "," + disabledRule, "", "", "", true},
			{"empty standby wins", "", primaryRule + `,{"_match_route_":["ai-route-model.fallback.internal"]}`, "", "", "", true},
			{"missing policy", "", strings.ReplaceAll(primaryRule, primary, "ai-route-other.internal"), "", "", "", true},
			{"scoped rule stays scoped", "", strings.Replace(primaryRule, `"_match_route_"`, `"_match_service_":["limited"],"_match_route_"`, 1), "", "", "", true},
			{"missing fresh admission", "", primaryRule, "", "", "", true},
			{"different account", "", primaryRule, "", "", "", true},
			{"different hop", "", primaryRule, "", "", "", true},
		} {
			for _, personal := range []bool{true, false} {
				mode := "team"
				if personal {
					mode = "personal"
				}
				t.Run(tc.name+"/"+mode, func(t *testing.T) {
					cfg := `{` + tc.defaults + `"_rules_":[` + tc.rules + `]}`
					h, start := test.NewTestHost([]byte(cfg))
					defer h.Reset()
					require.Equal(t, types.OnPluginStartStatusOK, start)
					id := h.InitializeHttpContext()
					require.NoError(t, h.SetRouteName(standby))
					op := teambilling.PersonalOperation
					team := ""
					if !personal {
						op = "usage"
						team = "57"
						require.NoError(t, h.SetProperty([]string{"wasm.teamId"}, []byte(team)))
						require.NoError(t, h.SetProperty([]string{teambilling.AdmissionRequestIDProperty}, []byte("original")))
					}
					boundRoute := standby
					if tc.name == "different hop" {
						boundRoute = primary
					}
					if tc.name == "different account" {
						require.NoError(t, h.SetProperty([]string{"wasm.teamId"}, []byte("98")))
					}
					binding, err := json.Marshal(map[string]any{"Route": boundRoute, "RequestID": "original", "Personal": personal, "TeamID": team})
					require.NoError(t, err)
					require.NoError(t, h.SetProperty([]string{teambilling.RouteFallbackProperty}, binding))
					if tc.name != "missing fresh admission" {
						require.NoError(t, h.SetProperty([]string{teambilling.OperationProperty}, []byte(op)))
					}
					require.NoError(t, h.SetProperty([]string{"wasm.providerType"}, []byte("openai")))
					require.NoError(t, h.SetProperty([]string{"wasm.requestModel"}, []byte("model")))
					action := h.CallOnRequestHeaders(id, [][2]string{{":method", "POST"}, {":path", "/v1/chat/completions"}, {":authority", "model.test"}, {OriginalAPIKey, "fixture"}, {"x-source", "desktop"}, {"request-id", "rewritten"}, {"x-higress-fallback-from", primary}}, false)
					if tc.reject {
						require.NotEqual(t, types.ActionContinue, action)
						require.EqualValues(t, 503, h.GetSentLocalResponse(id).StatusCode)
						h.CompleteHttpContext(id)
						h.Tick()
						require.Empty(t, h.GetCalloutAttributesFromContext(proxytest.PluginContextID))
						return
					}
					require.Equal(t, types.ActionContinue, action)
					require.Nil(t, h.GetSentLocalResponse(id))
					h.CallOnResponseHeaders(id, [][2]string{{":status", "200"}, {"content-type", "application/json"}}, false)
					h.CallOnResponseBody(id, []byte(`{"model":"model","usage":{"total_tokens":7,"prompt_tokens":3,"completion_tokens":4}}`), true)
					direct := h.GetCalloutAttributesFromContext(id)
					h.CompleteHttpContext(id)
					h.Tick()
					queued := h.GetCalloutAttributesFromContext(proxytest.PluginContextID)
					calls := direct
					cluster := "outbound|443||" + tc.service + ".dns"
					path := tc.path
					if !personal {
						require.Empty(t, direct)
						calls = queued
						cluster = "outbound|8080||" + tc.service + "-team.dns"
						path = teambilling.InternalTeamPath
					} else {
						require.Empty(t, queued)
					}
					require.Len(t, calls, 1)
					require.Equal(t, cluster, calls[0].Upstream)
					require.Contains(t, calls[0].Headers, [2]string{":path", path})
					var body TokenUsageReportRequest
					require.NoError(t, json.Unmarshal(calls[0].Body, &body))
					require.Equal(t, "original", body.RequestId)
					require.Equal(t, tc.source, body.ProductSource)
					if personal {
						require.Zero(t, body.TeamID)
					} else {
						require.EqualValues(t, 57, body.TeamID)
					}
				})
			}
		}
	})
}
