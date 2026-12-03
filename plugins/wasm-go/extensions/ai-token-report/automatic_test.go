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

func TestAutomaticReporting(t *testing.T) {
	const image = "ai-route-gemini-3.1-flash-image-preview-times.internal"
	const chat = "ai-route-deepseek-v4-flash.internal"
	const platform = "wujieai-open-platform"
	const create = "/wj-open/v2/open-platform/task/task_create"
	const config = `{"teamReportService":"team.internal.dns","_rules_":[{"_match_route_":["ai-route-gemini-3.1-flash-image-preview-times.internal","legacy"],"reportApiUrl":"https://old.test/legacy-report","reportServiceName":"old"}]}`
	test.RunTest(t, func(t *testing.T) {
		for _, tc := range []struct {
			name, route, method, path, op, settlement, sku, id, owner string
			rejected                                                  bool
			report                                                    string
		}{
			{"video forward skips outer usage", "wujieai-open-task-scheduling", "POST", "/wj-open/v2/task/seedance/video/create", "forward", "forward", "", "57", "", false, ""},
			{"video without admission", "wujieai-open-task-scheduling", "POST", "/wj-open/v2/task/minimax/video/create", "", "", "", "", "", true, ""},
			{"old balance plugin video read", "wujieai-open-task-scheduling", "GET", "/wj-open/v2/task/minimax/video/query?taskKey=x", "", "", "", "", "", false, ""},
			{"chat after rewrite", chat, "POST", "/rewritten", "usage", "", "", "57", "", false, "/internal/model/usage/team-report"},
			{"legacy v4 pro", "ai-route-deepseek-v4-pro.internal", "POST", "/v1/chat/completions", "usage", "", "", "57", "", false, "/internal/model/usage/team-report"},
			{"2535 empty search", "ai-route-deepseek.internal", "POST", "/v1/tools/search", "search", "", teambilling.SearchSKU, "57", "", false, ""},
			{"2535 successful search", "ai-route-deepseek.internal", "POST", "/v1/tools/search", "search", "", teambilling.SearchSKU, "57", "", false, "/internal/model/usage/team-report"},
			{"image after rewrite", image, "POST", "/rewritten", "image", "", teambilling.BananaSKU, "57", "", false, "/internal/model/usage/team-report"},
			{"outer submission", platform, "POST", create, "forward", "forward", "", "57", "", false, ""},
			{"previous forward marker with signed admission", platform, "POST", create, "forward", "task_create", "", "57", "", false, ""},
			{"crossed signing operations", platform, "POST", create, "forward", "task_create_sync", "", "57", "", true, ""},
			{"signed admission missing team", platform, "POST", create, "", "task_create", "", "", "", true, ""},
			{"signed admission with personal owner", platform, "POST", create, "", "task_create", "", "57", "4", true, ""},
			{"signed admission on another route", chat, "POST", "/v1/chat/completions", "forward", "task_create", "", "57", "", true, ""},
			{"free query", platform, "GET", "/wj-open/v2/open-platform/task/v2/task_info", "read", "", "", "", "", false, ""},
			{"missing admission for legacy chat", chat, "POST", "/v1/chat/completions", "", "", "", "", "", true, ""},
			{"missing admission for image", image, "POST", "/v1/images/generations", "", "", "", "", "", true, ""},
			{"forward marker without admission", platform, "POST", create, "forward", "forward", "", "", "", true, ""},
			{"missing forward marker", platform, "POST", create, "", "", "", "57", "", true, ""},
			{"incorrect image SKU", image, "POST", "/v1/images/generations", "image", "", "wrong", "57", "", true, ""},
			{"personal owner on legacy chat", chat, "POST", "/v1/chat/completions", "usage", "", "", "57", "4", true, ""},
			{"legacy ingress requires admission", "legacy", "POST", "/v1/chat/completions", "", "", "", "", "", true, ""},
			{"legacy ingress uses admitted team", "legacy", "POST", "/v1/chat/completions", "usage", "", "", "57", "", false, "/internal/model/usage/team-report"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h, start := test.NewTestHost([]byte(config))
				defer h.Reset()
				require.Equal(t, types.OnPluginStartStatusOK, start)
				id := h.InitializeHttpContext()
				require.NoError(t, h.SetRouteName(tc.route))
				for k, v := range map[string]string{teambilling.OperationProperty: tc.op, "wasm.teamBillingSettlement": tc.settlement, "wasm.teamId": tc.id, "wasm.teamPersonalOwnerUid": tc.owner, "wasm.teamBillingPerCallModel": tc.sku, "wasm.providerType": "openai", "wasm.requestModel": "test-chat"} {
					if v != "" {
						require.NoError(t, h.SetProperty([]string{k}, []byte(v)))
					}
				}
				headers := [][2]string{{":authority", "test.example"}, {":method", tc.method}, {":path", tc.path}, {OriginalAPIKey, "fixture"}, {"request-id", "run-1"}}
				action := h.CallOnRequestHeaders(id, headers, false)
				if tc.rejected {
					require.NotEqual(t, types.ActionContinue, action)
					require.Equal(t, uint32(503), h.GetSentLocalResponse(id).StatusCode)
					require.Empty(t, h.GetCalloutAttributesFromContext(id))
					return
				}
				require.Equal(t, types.ActionContinue, action)
				if tc.op == "image" {
					require.NoError(t, h.SetProperty([]string{"wasm.teamBillingPerCallModel"}, []byte("later-provider-model")))
				}
				h.CallOnResponseHeaders(id, [][2]string{{":status", "200"}, {"content-type", "application/json"}}, false)
				body := `{"model":"test-chat","usage":{"prompt_tokens":9,"completion_tokens":5,"total_tokens":14}}`
				if tc.op == "image" {
					body = `{"data":[{"url":"https://example.test/image.png"}]}`
				}
				if tc.op == "search" {
					body = `{"results":[{"url":"https://example.test/"}]}`
				}
				if tc.name == "2535 empty search" {
					body = `{"results":[]}`
				}
				h.CallOnResponseBody(id, []byte(body), true)
				calls := h.GetCalloutAttributesFromContext(id)
				if tc.id != "" || tc.op == "read" {
					require.Empty(t, calls)
					h.CompleteHttpContext(id)
					h.Tick()
					calls = h.GetCalloutAttributesFromContext(proxytest.PluginContextID)
				}
				if tc.report == "" {
					require.Empty(t, calls)
					return
				}
				require.Len(t, calls, 1)
				require.Contains(t, calls[0].Headers, [2]string{":path", tc.report})
				var payload TokenUsageReportRequest
				require.NoError(t, json.Unmarshal(calls[0].Body, &payload))
				require.Equal(t, "run-1", payload.RequestId)
				require.Zero(t, payload.PersonalOwnerUID)
				if tc.id != "" {
					require.EqualValues(t, 57, payload.TeamID)
				}
				if tc.name == "legacy v4 pro" {
					first := calls[0]
					// The receiver may already have committed when the response is lost.
					h.CallOnHttpCallResponse(first.CalloutID, [][2]string{{":status", "503"}}, nil, nil)
					for range 10 {
						h.Tick()
					}
					retries := h.GetCalloutAttributesFromContext(proxytest.PluginContextID)
					require.Len(t, retries, 1)
					require.Equal(t, first.Body, retries[0].Body)
					// A transport-level 200 carrying a business failure is not an acknowledgement.
					h.CallOnHttpCallResponse(retries[0].CalloutID, [][2]string{{":status", "200"}}, nil,
						[]byte(`{"data":{"success":false,"requestId":"run-1"}}`))
					for range 20 {
						h.Tick()
					}
					retries = h.GetCalloutAttributesFromContext(proxytest.PluginContextID)
					require.Len(t, retries, 1)
					require.Equal(t, first.Body, retries[0].Body)
					h.CallOnHttpCallResponse(retries[0].CalloutID, [][2]string{{":status", "200"}}, nil,
						[]byte(`{"data":{"success":true,"duplicate":true,"requestId":"run-1"}}`))
					for range 60 {
						h.Tick()
					}
					require.Empty(t, h.GetCalloutAttributesFromContext(proxytest.PluginContextID))
				}
				if tc.sku != "" {
					require.Equal(t, tc.sku, payload.Model)
				}
			})
		}
	})
}

func TestPluginTrialDoesNotReport(t *testing.T) {
	const config = `{"teamReportService":"team.internal.dns","reportApiUrl":"https://old.test/report","reportServiceName":"old"}`
	test.RunTest(t, func(t *testing.T) {
		for _, path := range []string{"/wj-open/v2/claw/aipc/plugin-trials/status", "/wj-open/v2/claw/aipc/plugin-trials/consume"} {
			h, start := test.NewTestHost([]byte(config))
			require.Equal(t, types.OnPluginStartStatusOK, start)
			id := h.InitializeHttpContext()
			require.NoError(t, h.SetRouteName("wujieai-claw"))
			action := h.CallOnRequestHeaders(id, [][2]string{{":method", "POST"}, {":authority", "test.example"}, {":path", path}, {teamUUIDHeader, "9943d4d9-d20b-49db-809d-88586f950fc7"}}, false)
			require.Equal(t, types.ActionContinue, action)
			h.CallOnResponseHeaders(id, [][2]string{{":status", "200"}, {"content-type", "application/json"}}, false)
			h.CallOnResponseBody(id, []byte(`{"data":{"allowed":true}}`), true)
			require.Empty(t, h.GetCalloutAttributesFromContext(id))
			h.CompleteHttpContext(id)
			h.Tick()
			require.Empty(t, h.GetCalloutAttributesFromContext(proxytest.PluginContextID))
			h.Reset()
		}
	})
}

func TestReportingWithoutTeamService(t *testing.T) {
	const config = `{"reportApiUrl":"https://pref-gate.wujieai.com/open-platform-private/model/usage/report","reportServiceName":"wujieai-pref","reportTimeout":3000}`
	test.RunTest(t, func(t *testing.T) {
		for _, tc := range []struct {
			name, operation, teamID                 string
			selector, version, redirected, rejected bool
		}{
			{"old balance with personal request", "", "", false, false, false, false},
			{"new balance with personal request", teambilling.PersonalOperation, "", false, false, false, false},
			{"admitted team", "usage", "57", false, true, false, false},
			{"missing service receipt", "usage", "57", false, true, false, true},
			{"missing admitted team", "usage", "", false, true, false, true},
			{"legacy team selector without admission", "", "", true, false, false, true},
			{"v2 without admission", "", "", false, true, false, true},
			{"standby without fresh admission", "", "", false, false, true, true},
			{"personal standby", teambilling.PersonalOperation, "", false, false, true, false},
			{"team standby with removed selectors", "usage", "57", false, false, true, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h, status := test.NewTestHost([]byte(config))
				defer h.Reset()
				require.Equal(t, types.OnPluginStartStatusOK, status)
				id := h.InitializeHttpContext()
				require.NoError(t, h.SetRouteName("ai-route-deepseek-v4-flash.internal"))
				require.NoError(t, h.SetProperty([]string{"wasm.providerType"}, []byte("openai")))
				require.NoError(t, h.SetProperty([]string{"wasm.requestModel"}, []byte("deepseek-flash")))
				if tc.operation != "" {
					require.NoError(t, h.SetProperty([]string{teambilling.OperationProperty}, []byte(tc.operation)))
				}
				if tc.teamID != "" {
					require.NoError(t, h.SetProperty([]string{teambilling.AdmissionRequestIDProperty}, []byte("receipt-1")))
					if tc.name != "missing service receipt" {
						require.NoError(t, h.SetProperty([]string{teambilling.AdmissionReceiptProperty}, []byte("dc7e6b06-4119-4372-afbd-e617b1078be7")))
					}
					require.NoError(t, h.SetProperty([]string{"wasm.teamId"}, []byte(tc.teamID)))
				}
				headers := [][2]string{{":authority", "model.test"}, {":method", "POST"}, {":path", "/v1/chat/completions"}, {OriginalAPIKey, "fixture"}, {"request-id", "receipt-1"}}
				if tc.name == "admitted team" {
					headers[4][1] = "rewritten-by-later-filter"
				}
				if tc.redirected {
					require.NoError(t, h.SetProperty([]string{teambilling.RouteFallbackProperty}, []byte("request-owned state")))
					require.NoError(t, h.SetRouteName("ai-route-deepseek-v4-flash-fallback.internal"))
					headers = append(headers, [2]string{"x-higress-fallback-from", "ai-route-deepseek-v4-flash.internal"})
				}
				if tc.selector {
					headers = append(headers, [2]string{teamUUIDHeader, "9943d4d9-d20b-49db-809d-88586f950fc7"})
				}
				if tc.version {
					headers = append(headers, [2]string{"X-Wujie-Billing-Version", "2"})
				}
				action := h.CallOnRequestHeaders(id, headers, false)
				if tc.rejected {
					require.NotNil(t, h.GetSentLocalResponse(id))
					require.Equal(t, uint32(503), h.GetSentLocalResponse(id).StatusCode)
					require.Empty(t, h.GetCalloutAttributesFromContext(id))
					return
				}
				require.Equal(t, types.ActionContinue, action)
				h.CallOnResponseHeaders(id, [][2]string{{":status", "200"}, {"content-type", "application/json"}}, false)
				h.CallOnResponseBody(id, []byte(`{"model":"deepseek-flash","usage":{"prompt_tokens":9,"completion_tokens":5,"total_tokens":14}}`), true)
				calls := h.GetCalloutAttributesFromContext(id)
				if tc.teamID != "" {
					require.Empty(t, calls)
					h.CompleteHttpContext(id)
					h.Tick()
					calls = h.GetCalloutAttributesFromContext(proxytest.PluginContextID)
				}
				require.Len(t, calls, 1)
				var body TokenUsageReportRequest
				require.NoError(t, json.Unmarshal(calls[0].Body, &body))
				require.Equal(t, "receipt-1", body.RequestId)
				if tc.teamID != "" {
					require.Equal(t, "outbound|443||wujieai-pref.dns", calls[0].Upstream)
					require.Contains(t, calls[0].Headers, [2]string{":path", "/open-platform-private/model/usage/report"})
					require.Zero(t, body.TeamID)
					require.Equal(t, "dc7e6b06-4119-4372-afbd-e617b1078be7", body.AdmissionReceipt)
				} else {
					require.Equal(t, "outbound|443||wujieai-pref.dns", calls[0].Upstream)
					require.Contains(t, calls[0].Headers, [2]string{":path", "/open-platform-private/model/usage/report"})
					require.Zero(t, body.TeamID)
				}
			})
		}
	})
}
