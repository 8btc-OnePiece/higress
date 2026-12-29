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

func TestSoulPersonalDelivery(t *testing.T) {
	const event = "wjap-892b2420-ddf0-4fee-97f9-2f1e9963334e"
	const sku = "higgsfield-ai/soul/v2/standard-1080p"
	for _, tc := range []string{"completed", "creation", "failed", "wrong-id", "no-snapshot", "team-mixed", "other-sku", "missing-key"} {
		t.Run(tc, func(t *testing.T) {
			test.RunTest(t, func(t *testing.T) {
				cfg := json.RawMessage(`{"requireTeamId":true,"reportApiUrl":"https://billing.test/model/usage/report","reportServiceName":"billing","teamReportService":"onepiece-open-platform-internal.dns"}`)
				h, start := test.NewTestHost(cfg)
				defer h.Reset()
				require.Equal(t, types.OnPluginStartStatusOK, start)
				id := h.InitializeHttpContext()
				set := func(k, v string) { require.NoError(t, h.SetProperty([]string{k}, []byte(v))) }
				if tc != "no-snapshot" {
					set(teambilling.OperationProperty, "soul-personal")
				}
				if tc == "team-mixed" {
					set("wasm.teamId", "57")
				}
				if tc == "other-sku" {
					set("wasm.teamBillingPerCallModel", "image")
				} else {
					set("wasm.teamBillingPerCallModel", sku)
				}
				set("wasm.soulBusinessRequestID", event)
				expected := "original"
				if tc == "creation" {
					expected = "creation-receipt-not-billable"
				}
				if tc == "wrong-id" {
					expected = "other"
				}
				set("wasm.soulExpectedRequestID", expected)
				headers := [][2]string{{":authority", "model.test"}, {":method", "GET"}, {":path", "/requests/original/status"}, {"request-id", "rewritten"}, {WujieTaskID, "111"}}
				if tc != "missing-key" {
					headers = append(headers, [2]string{OriginalAPIKey, "fixture"})
				}
				action := h.CallOnRequestHeaders(id, headers, false)
				switch tc {
				case "no-snapshot", "team-mixed", "other-sku", "missing-key":
					require.NotEqual(t, types.ActionContinue, action)
					return
				}
				require.Equal(t, types.ActionContinue, action)
				h.CallOnResponseHeaders(id, [][2]string{{":status", "200"}, {"content-type", "application/json"}}, false)
				status := "completed"
				if tc == "failed" {
					status = "failed"
				}
				h.CallOnResponseBody(id, []byte(`{"request_id":"original","status":"`+status+`","images":[{"url":"https://example.test/a"}]}`), true)
				h.CompleteHttpContext(id)
				h.Tick()
				calls := h.GetCalloutAttributesFromContext(proxytest.PluginContextID)
				if tc != "completed" {
					require.Empty(t, calls)
					return
				}
				require.Len(t, calls, 1)
				require.Contains(t, calls[0].Headers, [2]string{":path", "/model/usage/report"})
				var payload map[string]any
				require.NoError(t, json.Unmarshal(calls[0].Body, &payload))
				require.Equal(t, event, payload["requestId"])
				require.Equal(t, sku, payload["model"])
				require.Equal(t, "111", payload["taskId"])
				require.Equal(t, "fixture", payload["userKey"])
				require.NotContains(t, payload, "teamId")
				require.NotContains(t, payload, "personalOwnerUid")
				h.CallOnHttpCallResponse(calls[0].CalloutID, [][2]string{{":status", "503"}}, nil, nil)
				for range 10 {
					h.Tick()
				}
				retry := h.GetCalloutAttributesFromContext(proxytest.PluginContextID)
				require.Len(t, retry, 1)
				require.Equal(t, calls[0].Body, retry[0].Body)
				h.CallOnHttpCallResponse(retry[0].CalloutID, [][2]string{{":status", "200"}}, nil, []byte(`{"data":{"success":true,"request_id":"`+event+`"}}`))
				for range 25 {
					h.Tick()
				}
				require.Empty(t, h.GetCalloutAttributesFromContext(proxytest.PluginContextID))
			})
		})
	}
}
