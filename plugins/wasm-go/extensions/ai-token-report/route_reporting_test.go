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

func TestRouteReporting(t *testing.T) {
	const globalURL = `"reportApiUrl":"https://global.test/usage",`
	const globalService = `"teamReportService":"global-team.dns",`
	const routeURL = `"reportApiUrl":"https://billing.test/route/report","reportServiceName":"route-billing",`
	const routeSource = `"source":{"headerName":"x-app","allowedValues":["desktop"],"fallbackValue":"other"}`
	const defaultCluster = "outbound|443||route-billing.dns"
	const globalCluster = "outbound|8080||global-team.dns"
	const personalCluster = "outbound|443||route-billing.dns"

	test.RunTest(t, func(t *testing.T) {
		for _, tc := range []struct {
			name, global, rule, operation, teamID, cluster, app, wantSource string
		}{
			{"old global admission and route only", "", routeURL, "usage", "57", "outbound|8080||onepiece-open-platform-internal.dns", "desktop", "desktop"},
			{"route only", "", routeURL, "usage", "57", defaultCluster, "desktop", "desktop"},
			{"global URL and route source", globalURL, routeURL, "usage", "57", defaultCluster, "desktop", "desktop"},
			{"new receipt with explicit private service", globalService, routeURL, "usage", "57", globalCluster, "desktop", "desktop"},
			{"inherited explicit team service", globalService, routeURL, "usage", "57", globalCluster, "desktop", "desktop"},
			{"route only with explicit team service", "", routeURL + `"teamReportService":"route-team.dns",`, "usage", "57", "outbound|8080||route-team.dns", "desktop", "desktop"},
			{"route team service overrides global", globalService, routeURL + `"teamReportService":"route-team.dns",`, "usage", "57", "outbound|8080||route-team.dns", "desktop", "desktop"},
			{"route source only with inherited delivery", globalService, "", "usage", "57", globalCluster, "desktop", "desktop"},
			{"route source allowlist", globalURL + `"source":{"headerName":"x-global","allowedValues":["global"]},`, routeURL, "usage", "57", defaultCluster, "unlisted", "other"},
			{"route forbids usage", globalURL, routeURL + `"disableOpenaiUsage":true,`, "usage", "57", "", "desktop", ""},
			{"missing admission", "", routeURL, "usage", "", "", "desktop", ""},
			{"no reporting destination", "", "", "usage", "57", "", "desktop", ""},
			{"legacy personal, route only", "", routeURL, "", "", personalCluster, "desktop", "desktop"},
			{"admitted personal, global and rule", globalURL, routeURL, teambilling.PersonalOperation, "", personalCluster, "desktop", "desktop"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfg := "{" + tc.global + `"_rules_":[{"_match_route_":["ai-route-chat.internal"],` + tc.rule + routeSource + "}]}"
				h, start := test.NewTestHost([]byte(cfg))
				defer h.Reset()
				require.Equal(t, types.OnPluginStartStatusOK, start)
				id := h.InitializeHttpContext()
				require.NoError(t, h.SetRouteName("ai-route-chat.internal"))
				for k, v := range map[string]string{teambilling.OperationProperty: tc.operation, "wasm.teamId": tc.teamID, "wasm.providerType": "openai", "wasm.requestModel": "model"} {
					if v != "" {
						require.NoError(t, h.SetProperty([]string{k}, []byte(v)))
					}
				}
				if tc.teamID != "" && (tc.cluster == defaultCluster || tc.name == "new receipt with explicit private service") {
					require.NoError(t, h.SetProperty([]string{teambilling.AdmissionReceiptProperty}, []byte("dc7e6b06-4119-4372-afbd-e617b1078be7")))
				}
				h.CallOnRequestHeaders(id, [][2]string{{":method", "POST"}, {":authority", "model.test"}, {":path", "/v1/chat/completions"},
					{OriginalAPIKey, "fixture"}, {"request-id", " - "}, {"x-request-id", "receipt"}, {"x-app", tc.app}, {"x-global", "global"}}, false)
				if tc.cluster == "" {
					require.NotNil(t, h.GetSentLocalResponse(id))
					require.EqualValues(t, 503, h.GetSentLocalResponse(id).StatusCode)
					require.Empty(t, h.GetCalloutAttributesFromContext(id))
					h.CompleteHttpContext(id)
					h.Tick()
					require.Empty(t, h.GetCalloutAttributesFromContext(proxytest.PluginContextID))
					return
				}
				require.Nil(t, h.GetSentLocalResponse(id))
				h.CallOnResponseHeaders(id, [][2]string{{":status", "200"}, {"content-type", "application/json"}}, false)
				h.CallOnResponseBody(id, []byte(`{"model":"model","usage":{"total_tokens":7,"prompt_tokens":3,"completion_tokens":4}}`), true)
				calls := h.GetCalloutAttributesFromContext(id)
				h.CompleteHttpContext(id)
				h.Tick()
				queued := h.GetCalloutAttributesFromContext(proxytest.PluginContextID)
				wantPath := "/route/report"
				var wantTeam int64
				if tc.teamID == "" {
					require.Empty(t, queued)
				} else {
					require.Empty(t, calls)
					calls, wantTeam, wantPath = queued, 57, "/internal/model/usage/team-report"
				}
				if tc.teamID != "" && (tc.cluster == defaultCluster || tc.name == "new receipt with explicit private service") {
					wantPath = "/route/report"
					if tc.name == "new receipt with explicit private service" {
						wantPath = "/model/usage/report"
					}
					wantTeam = 0
				}
				require.Len(t, calls, 1)
				require.Equal(t, tc.cluster, calls[0].Upstream)
				require.Contains(t, calls[0].Headers, [2]string{":path", wantPath})
				var report TokenUsageReportRequest
				require.NoError(t, json.Unmarshal(calls[0].Body, &report))
				require.Equal(t, wantTeam, report.TeamID)
				if tc.teamID != "" && (tc.cluster == defaultCluster || tc.name == "new receipt with explicit private service") {
					require.Equal(t, "dc7e6b06-4119-4372-afbd-e617b1078be7", report.AdmissionReceipt)
				}
				require.Equal(t, tc.wantSource, report.ProductSource)
				require.Equal(t, "receipt", report.RequestId)
				require.EqualValues(t, 7, report.TotalToken)
				if tc.name == "route only" {
					h.CallOnHttpCallResponse(calls[0].CalloutID, [][2]string{{":status", "503"}}, nil, nil)
					for range 10 {
						h.Tick()
					}
					retry := h.GetCalloutAttributesFromContext(proxytest.PluginContextID)
					require.Len(t, retry, 1)
					require.Equal(t, tc.cluster, retry[0].Upstream)
					require.Equal(t, calls[0].Body, retry[0].Body)
					h.CallOnHttpCallResponse(retry[0].CalloutID, [][2]string{{":status", "200"}}, nil, []byte(`{"data":{"success":true,"requestId":"receipt"}}`))
					for range 20 {
						h.Tick()
					}
					require.Empty(t, h.GetCalloutAttributesFromContext(proxytest.PluginContextID))
				}
			})
		}
	})
}

// The host exposes matched configuration only in Go mode. The HTTP tests above
// verify the same destinations through a compiled Wasm module.
func TestRouteDeliveryQueueReuse(t *testing.T) {
	const cfg = `{"reportApiUrl":"https://local.test/report","reportTimeout":1200,"_rules_":[
		{"_match_route_":["ai-route-share.internal"],"reportApiUrl":"https://local.test/report"},
		{"_match_route_":["ai-route-timeout.internal"],"reportApiUrl":"https://local.test/report","reportTimeout":2800}
	]}`
	host, start := test.NewTestHost([]byte(cfg))
	defer host.Reset()
	require.Equal(t, types.OnPluginStartStatusOK, start)
	queueFor := func(route string) *teamDelivery {
		t.Helper()
		require.NoError(t, host.SetRouteName(route))
		raw, err := host.GetMatchConfig()
		require.NoError(t, err)
		queue := raw.(*TokenUsageReportConfig).automaticDelivery
		require.NotNil(t, queue)
		return queue
	}
	global := queueFor("ai-route-global.internal")
	require.EqualValues(t, 1200, global.timeout)
	require.Same(t, global, queueFor("ai-route-share.internal"))
	local := queueFor("ai-route-timeout.internal")
	require.NotSame(t, global, local)
	require.EqualValues(t, 2800, local.timeout)
	require.Equal(t, global.cluster.ClusterName(), local.cluster.ClusterName())
}

func TestCrossRoutePendingLimit(t *testing.T) {
	const cfg = `{"_rules_":[
  {"_match_route_":["a","c"],"reportApiUrl":"https://billing.test/usage"},
  {"_match_route_":["b"],"reportApiUrl":"https://billing.test/other","reportTimeout":2400},
  {"_match_route_":["d"],"reportApiUrl":"https://billing.test/usage"}
 ]}`
	h, status := test.NewTestHost([]byte(cfg))
	defer h.Reset()
	require.Equal(t, types.OnPluginStartStatusOK, status)
	queue := func(route string) *teamDelivery {
		t.Helper()
		require.NoError(t, h.SetRouteName(route))
		raw, err := h.GetMatchConfig()
		require.NoError(t, err)
		return raw.(*TokenUsageReportConfig).automaticDelivery
	}
	a, b := queue("a"), queue("b")
	require.Same(t, a, queue("d"))
	require.NotSame(t, a, b)
	for i := 0; i < maxPendingTeamReports/2; i++ {
		require.NotNil(t, a.reserve("a"))
		require.NotNil(t, b.reserve("b"))
	}
	require.Nil(t, a.reserve("overflow"))
	require.Nil(t, b.reserve("overflow"))
	for event := range a.buffer.pending {
		delete(a.buffer.pending, event)
		break
	}
	require.NotNil(t, b.reserve("after-release"))
	require.Nil(t, a.reserve("overflow"))
}
