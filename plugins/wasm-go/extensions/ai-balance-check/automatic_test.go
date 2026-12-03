package main

import (
	"testing"

	"github.com/alibaba/higress/plugins/wasm-go/pkg/teambilling"
	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm"
	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm/types"
	"github.com/higress-group/wasm-go/pkg/test"
	"github.com/stretchr/testify/require"
)

func TestAutomaticAdmission(t *testing.T) {
	const image = "ai-route-gemini-3.1-flash-image-preview-times.internal"
	const chat = "ai-route-deepseek-v4-flash.internal"
	const platform = "wujieai-open-platform"
	const create = "/wj-open/v2/open-platform/task/task_create"
	const selected = "9943d4d9-d20b-49db-809d-88586f950fc7"
	const config = `{"teamApiUrl":"https://admission.test/admit","serviceName":"billing","_rules_":[{"_match_route_":["wujieai-open-platform","wujieai-open-task-scheduling","ai-route-gemini-3.1-flash-image-preview-times.internal"],"apiUrl":"https://billing.test/personal","serviceName":"legacy"}]}`
	test.RunTest(t, func(t *testing.T) {
		for _, tc := range []struct {
			name, route, method, path, version, team, call, op string
			status                                             uint32
		}{
			{"old Seedance create", "wujieai-open-task-scheduling", "POST", "/wj-open/v2/task/seedance/video/create", "", "", "/admit", "forward", 0},
			{"selected MiniMax create", "wujieai-open-task-scheduling", "POST", "/wj-open/v2/task/minimax/video/create", "2", selected, "/admit", "forward", 0},
			{"missing video team", "wujieai-open-task-scheduling", "POST", "/wj-open/v2/task/seedance/video/create", "2", "", "", "", 400},
			{"old Seedance query", "wujieai-open-task-scheduling", "GET", "/wj-open/v2/task/seedance/video/query?taskKey=x", "", "", "", "read", 0},
			{"selected MiniMax query", "wujieai-open-task-scheduling", "GET", "/wj-open/v2/task/minimax/video/query?taskKey=x", "2", selected, "", "read", 0},
			{"other scheduling operation retains check", "wujieai-open-task-scheduling", "POST", "/wj-open/v2/task/minimax/video/query", "", "", "/personal", "", 0},
			{"old image selects default", image, "POST", "/v1/images/generations", "", "", "/admit", "image", 0},
			{"selected image", image, "POST", "/v1/images/edits?x=1", "2", selected, "/admit", "image", 0},
			{"chat uses selected team", chat, "POST", "/v1/chat/completions", "2", selected, "/admit", "usage", 0},
			{"legacy chat uses default", chat, "POST", "/v1/chat/completions", "", "", "/admit", "usage", 0},
			{"chat missing team", chat, "POST", "/v1/chat/completions", "2", "", "", "", 400},
			{"selected task", platform, "POST", create, "2", selected, "/admit", "forward", 0},
			{"old task uses default", platform, "POST", create, "", "", "/admit", "forward", 0},
			{"task missing team", platform, "POST", create, "2", "", "", "", 400},
			{"image missing team", image, "POST", "/v1/images/generations", "2", "", "", "", 400},
			{"task query is free", platform, "GET", "/wj-open/v2/open-platform/task/v2/task_info?taskKey=x", "2", selected, "", "read", 0},
			{"other unmarked prefix path retains old check", platform, "GET", "/wj-open/v2/other", "", "", "/personal", "", 0},
			{"2535 sync submission", platform, "POST", create + "_sync", "2", selected, "/admit", "forward", 0},
			{"old image model with team", "ai-route-banana.internal", "POST", "/v1/images/generations", "", selected, "/admit", "usage", 0},
			{"custom named legacy provider", "preexisting-llm", "POST", "/vendor/chat/invoke", "", "", "/admit", "usage", 0},
			{"legacy v4 pro resolves default", "ai-route-deepseek-v4-pro.internal", "POST", "/v1/chat/completions", "", "", "/admit", "usage", 0},
			{"2535 inner search", "ai-route-deepseek.internal", "POST", "/v1/tools/search", "2", selected, "/admit", "search", 0},
			{"trial status", "wujieai-claw", "POST", "/wj-open/v2/claw/aipc/plugin-trials/status", "", selected, "", "", 0},
			{"trial consume", "wujieai-claw", "POST", "/wj-open/v2/claw/aipc/plugin-trials/consume", "", selected, "", "", 0},
			{"other legacy route retains global pass", "unrelated", "POST", "/other", "", "", "", "", 0},
			{"invalid version", image, "POST", "/v1/images/generations", "3", selected, "", "", 400},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h, status := test.NewTestHost([]byte(config))
				defer h.Reset()
				require.Equal(t, types.OnPluginStartStatusOK, status)
				require.NoError(t, h.SetRouteName(tc.route))
				if tc.route == "preexisting-llm" {
					require.NoError(t, h.SetProperty([]string{"wasm.providerType"}, []byte("openai")))
				}
				headers := [][2]string{{":authority", "test.example"}, {":path", tc.path}, {":method", tc.method}, {OriginalAPIKey, "fixture"}}
				if tc.version != "" {
					headers = append(headers, [2]string{"X-Wujie-Billing-Version", tc.version})
				}
				if tc.team != "" {
					headers = append(headers, [2]string{teamUUIDHeader, tc.team})
				}
				action := h.CallOnHttpRequestHeaders(headers)
				if tc.path == create || tc.path == create+"_sync" {
					require.Equal(t, types.HeaderStopIteration, action)
					require.Empty(t, h.GetHttpCalloutAttributes())
					body := `{"taskCode":2534}`
					if tc.name == "selected task" {
						body = `{"task_code":2534}`
					}
					if tc.path == create+"_sync" {
						body = `{"taskCode":2535}`
					}
					action = h.CallOnHttpRequestBody([]byte(body))
				}
				calls := h.GetHttpCalloutAttributes()
				if tc.status != 0 {
					require.NotNil(t, h.GetLocalResponse())
					require.Equal(t, tc.status, h.GetLocalResponse().StatusCode)
					require.Empty(t, calls)
					return
				}
				require.Nil(t, h.GetLocalResponse())
				if tc.call != "" {
					require.Len(t, calls, 1)
					require.Contains(t, calls[0].Headers, [2]string{":path", tc.call})
					if tc.call == "/admit" {
						if tc.path == create || tc.path == create+"_sync" {
							require.Equal(t, types.DataStopIterationAndBuffer, action)
						} else {
							require.Equal(t, types.HeaderStopAllIterationAndWatermark, action)
						}
						want := "{}"
						if tc.team != "" {
							want = `{"teamUuid":"` + selected + `"}`
						}
						require.JSONEq(t, want, string(calls[0].Body))
						h.CallOnHttpCall([][2]string{{":status", "200"}}, []byte(`{"teamId":"57","teamUuid":"`+selected+`"}`))
						require.Nil(t, h.GetLocalResponse())
						v, _ := proxywasm.GetProperty([]string{teamIDProperty})
						require.Equal(t, "57", string(v))
						if tc.op == "forward" {
							v, _ := proxywasm.GetHttpRequestHeader(teamUUIDHeader)
							require.Equal(t, selected, v)
						}
						if tc.op == "image" {
							v, _ := proxywasm.GetProperty([]string{"wasm.teamBillingPerCallModel"})
							require.Equal(t, teambilling.BananaSKU, string(v))
						}
					}
				} else {
					require.Empty(t, calls)
				}
				if tc.route == "wujieai-claw" {
					team, err := proxywasm.GetHttpRequestHeader(teamUUIDHeader)
					require.NoError(t, err)
					require.Equal(t, selected, team)
				}
				if tc.op != "" {
					v, _ := proxywasm.GetProperty([]string{teambilling.OperationProperty})
					require.Equal(t, tc.op, string(v))
				}
			})
		}
	})
}

func TestSharedTaskEntryPreservesOtherTaskTypes(t *testing.T) {
	const config = `{"teamApiUrl":"https://admission.test/admit","serviceName":"billing"}`
	test.RunTest(t, func(t *testing.T) {
		h, start := test.NewTestHost([]byte(config))
		defer h.Reset()
		require.Equal(t, types.OnPluginStartStatusOK, start)
		require.NoError(t, h.SetRouteName("wujieai-open-platform"))
		require.Equal(t, types.HeaderStopIteration, h.CallOnHttpRequestHeaders([][2]string{
			{":method", "POST"}, {":path", "/wj-open/v2/open-platform/task/task_create"}, {":authority", "test.example"}, {"content-type", "application/json"},
		}))
		require.Equal(t, types.DataContinue, h.CallOnHttpRequestBody([]byte(`{"taskCode":2504,"param":"{}"}`)))
		require.Empty(t, h.GetHttpCalloutAttributes())
		require.Nil(t, h.GetLocalResponse())
		value, err := proxywasm.GetProperty([]string{teambilling.OperationProperty})
		require.NoError(t, err)
		require.Equal(t, "business-task", string(value))
	})
}

func TestVideoChildTaskCode(t *testing.T) {
	const team = "9943d4d9-d20b-49db-809d-88586f950fc7"
	const config = `{"teamApiUrl":"https://admission.test/admit","serviceName":"billing"}`
	test.RunTest(t, func(t *testing.T) {
		for _, tc := range []struct {
			name, body string
			rejected   bool
		}{
			{"modelgate", `{"task_code":2508,"param":"{}"}`, false},
			{"pixmax", `{"task_code":2509,"param":"{}"}`, false},
			{"minimax", `{"task_code":2513,"param":"{}"}`, false},
			{"halo", `{"task_code":2514,"param":"{}"}`, false},
			{"matching codes", `{"taskCode":2513,"task_code":2513}`, false},
			{"conflicting codes", `{"taskCode":2513,"task_code":2534}`, true},
			{"missing code", `{"param":"{}"}`, true},
			{"invalid code", `{"task_code":0}`, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h, start := test.NewTestHost([]byte(config))
				defer h.Reset()
				require.Equal(t, types.OnPluginStartStatusOK, start)
				require.NoError(t, h.SetRouteName("wujieai-open-platform"))
				require.Equal(t, types.HeaderStopIteration, h.CallOnHttpRequestHeaders([][2]string{
					{":method", "POST"}, {":path", "/wj-open/v2/open-platform/task/task_create"}, {":authority", "test.example"},
					{"content-type", "application/json"}, {"X-Wujie-Billing-Version", "2"}, {teamUUIDHeader, team},
				}))
				action := h.CallOnHttpRequestBody([]byte(tc.body))
				if tc.rejected {
					require.NotNil(t, h.GetLocalResponse())
					require.EqualValues(t, 400, h.GetLocalResponse().StatusCode)
					return
				}
				require.Nil(t, h.GetLocalResponse())
				require.Equal(t, types.DataContinue, action)
				op, err := proxywasm.GetProperty([]string{teambilling.OperationProperty})
				require.NoError(t, err)
				require.Equal(t, "business-task", string(op))
				selector, err := proxywasm.GetHttpRequestHeader(teamUUIDHeader)
				require.NoError(t, err)
				require.Equal(t, team, selector)
				require.Empty(t, h.GetHttpCalloutAttributes())
			})
		}
	})
}

func TestExplicitUnavailablePrecedesFreeQuery(t *testing.T) {
	const config = `{"teamApiUrl":"https://billing.test/admit","serviceName":"billing","_rules_":[{"_match_route_":["wujieai-open-platform"],"apiUrl":"https://billing.test/legacy","teamApiUrl":"https://billing.test/admit","serviceName":"billing","teamBilling":true,"teamRouteMode":"strict","teamSettlement":"unavailable"}]}`
	test.RunTest(t, func(t *testing.T) {
		for _, version := range []string{"", "2"} {
			t.Run("version-"+version, func(t *testing.T) {
				h, start := test.NewTestHost([]byte(config))
				defer h.Reset()
				require.Equal(t, types.OnPluginStartStatusOK, start)
				require.NoError(t, h.SetRouteName("wujieai-open-platform"))
				headers := [][2]string{{":authority", "test.example"}, {":method", "GET"}, {":path", "/wj-open/v2/open-platform/task/v2/task_info?taskKey=x"}, {teamUUIDHeader, "3493d4d9-d20b-49db-809d-88586f950fc7"}}
				if version != "" {
					headers = append(headers, [2]string{"X-Wujie-Billing-Version", version})
				}
				h.CallOnHttpRequestHeaders(headers)
				require.NotNil(t, h.GetLocalResponse())
				require.EqualValues(t, 503, h.GetLocalResponse().StatusCode)
				require.Empty(t, h.GetHttpCalloutAttributes())
			})
		}
	})
}

func TestRouteAdmissionWithoutGlobalConfig(t *testing.T) {
	const chat = "ai-route-deepseek-v4-flash.internal"
	const personal = "/wj-open/v2/account/aipc/credit/status"
	const admission = teambilling.InternalTeamPath
	const selected = "9943d4d9-d20b-49db-809d-88586f950fc7"
	const config = `{"_rules_":[{"_match_route_":["ai-route-deepseek-v4-flash.internal","business"],"serviceName":"wujieai-pref","apiUrl":"https://pref-gate.wujieai.com/wj-open/v2/account/aipc/credit/status","apiTimeout":3000}]}`
	test.RunTest(t, func(t *testing.T) {
		for _, tc := range []struct {
			name, route, version, team, path, operation string
			status                                      uint32
		}{
			{"legacy personal", chat, "", "", personal, teambilling.PersonalOperation, 0},
			{"legacy selected team", chat, "", selected, admission, "usage", 0},
			{"v2 selected team", chat, "2", selected, admission, "usage", 0},
			{"v2 missing team", chat, "2", "", "", "", 400},
			{"malformed team", chat, "", "invalid", "", "", 400},
			{"unsupported version", chat, "3", selected, "", "", 400},
			{"business headers stay route-local", "business", "", selected, personal, "", 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h, status := newRouteBillingHost(t, config)
				defer h.Reset()
				require.Equal(t, types.OnPluginStartStatusOK, status)
				require.NoError(t, h.SetRouteName(tc.route))
				headers := [][2]string{{":authority", "model.test"}, {":method", "POST"}, {":path", "/v1/chat/completions"}, {OriginalAPIKey, "fixture"}, {"request-id", " - "}, {"x-request-id", "test-request"}}
				if tc.version != "" {
					headers = append(headers, [2]string{"X-Wujie-Billing-Version", tc.version})
				}
				if tc.team != "" {
					headers = append(headers, [2]string{teamUUIDHeader, tc.team})
				}
				h.CallOnHttpRequestHeaders(headers)
				calls := h.GetHttpCalloutAttributes()
				if tc.status != 0 {
					require.NotNil(t, h.GetLocalResponse())
					require.Equal(t, tc.status, h.GetLocalResponse().StatusCode)
					require.Empty(t, calls)
					return
				}
				require.Nil(t, h.GetLocalResponse())
				require.Len(t, calls, 1)
				if tc.operation != "usage" {
					require.Equal(t, "outbound|443||wujieai-pref.dns", calls[0].Upstream)
				}
				require.Contains(t, calls[0].Headers, [2]string{":path", tc.path})
				if tc.operation == "usage" {
					require.Contains(t, calls[0].Headers, [2]string{":method", "GET"})
					require.Equal(t, "outbound|8080||onepiece-open-platform-internal.dns", calls[0].Upstream)
					require.Contains(t, calls[0].Headers, [2]string{"gate-api-key", "fixture"})
					require.Contains(t, calls[0].Headers, [2]string{"X-Wujie-Team-Id", selected})
					require.Contains(t, calls[0].Headers, [2]string{"X-Wujie-Model-Request-Id", "test-request"})
					require.Empty(t, calls[0].Body)
					h.CallOnHttpCall([][2]string{{":status", "200"}}, []byte(`{"receipt":"dc7e6b06-4119-4372-afbd-e617b1078be7","teamId":"57","teamUuid":"`+selected+`"}`))
					require.Nil(t, h.GetLocalResponse())
					id, err := proxywasm.GetProperty([]string{teamIDProperty})
					require.NoError(t, err)
					require.Equal(t, "57", string(id))
				}
				op, _ := proxywasm.GetProperty([]string{teambilling.OperationProperty})
				require.Equal(t, tc.operation, string(op))
			})
		}
	})
}
