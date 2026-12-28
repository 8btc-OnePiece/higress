package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/alibaba/higress/plugins/wasm-go/pkg/teambilling"
	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm/proxytest"
	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm/types"
	"github.com/higress-group/wasm-go/pkg/test"
	"github.com/stretchr/testify/require"
)

const matpoolFixtureSigningKey = "00000000000000000000000000000000"

func TestMatpoolSignedAttribution(t *testing.T) {
	const maxTask = "9223372036854775807"
	const source = "Harness_CLI-1"
	const requestBody = `{"model":"upstream-model"}`
	const streamingRequestBody = `{"model":"upstream-model","stream":true}`
	const responseBody = `{"model":"upstream-model","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`
	const sourceConfig = `,"source":{"headerName":"X-Product","allowedValues":["Harness_CLI-1","changed"],"fallbackValue":"other"}`
	const baseConfig = `{"reportApiUrl":"https://billing.test/usage","teamReportService":"billing.dns"`
	const isolatedConfig = `,"matpool":{"accountRef":"fixture","signingKey":"` + matpoolFixtureSigningKey + `"}`

	test.RunTest(t, func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			taskHeaders [][2]string
			source      string
			wantTask    string
			wantSource  string
			team        bool
		}{
			{name: "enterprise max int64", taskHeaders: [][2]string{{WujieTaskID, maxTask}}, source: source, wantTask: maxTask, wantSource: source, team: true},
			{name: "personal with task", taskHeaders: [][2]string{{"Wujie_Task_Id", "0042"}}, source: source, wantTask: "42", wantSource: source},
			{name: "personal without task or source", wantSource: "unknown"},
			{name: "invalid source", source: "bad.source", wantSource: "other"},
			{name: "unlisted source", source: "unlisted", wantSource: "other"},
			{name: "empty task", taskHeaders: [][2]string{{WujieTaskID, ""}}, source: source, wantSource: source},
			{name: "zero task", taskHeaders: [][2]string{{WujieTaskID, "0"}}, source: source, wantSource: source},
			{name: "negative task", taskHeaders: [][2]string{{WujieTaskID, "-1"}}, source: source, wantSource: source},
			{name: "plus sign", taskHeaders: [][2]string{{WujieTaskID, "+1"}}, source: source, wantSource: source},
			{name: "whitespace", taskHeaders: [][2]string{{WujieTaskID, " 42 "}}, source: source, wantSource: source},
			{name: "overflow", taskHeaders: [][2]string{{WujieTaskID, "9223372036854775808"}}, source: source, wantSource: source},
			{name: "non-decimal task", taskHeaders: [][2]string{{WujieTaskID, "1e2"}}, source: source, wantSource: source},
			{name: "non-ASCII digits", taskHeaders: [][2]string{{WujieTaskID, "１２"}}, source: source, wantSource: source},
			{name: "combined task values", taskHeaders: [][2]string{{WujieTaskID, "42,43"}}, source: source, wantSource: source},
			{name: "repeated task header", taskHeaders: [][2]string{{WujieTaskID, "42"}, {"Wujie_Task_Id", "43"}}, source: source, wantSource: source},
		} {
			t.Run(tc.name, func(t *testing.T) {
				path := "/v1/chat/completions"
				business := "456"
				props := map[string]string{
					"wasm.billingProviderId":      "matpool",
					"wasm.providerType":           "openai",
					"wasm.requestModel":           "public-model",
					teambilling.OperationProperty: teambilling.PersonalOperation,
				}
				if tc.team {
					path = "/v1-ent/v1/chat/completions"
					business = "789"
					props["wasm.teamId"] = "123"
					props[teambilling.OperationProperty] = "usage"
					props[teambilling.AdmissionRequestIDProperty] = business
				}
				baseHeaders := [][2]string{{":authority", "model.test"}, {":method", "POST"}, {":path", path}, {"content-type", "application/json"}, {OriginalAPIKey, "fixture-key"}, {"x-request-id", "123"}, {"request-id", "456"}}
				if tc.team {
					baseHeaders = append(baseHeaders, [2]string{"X-Wujie-Billing-Version", "2"})
				}
				headers := append(append([][2]string(nil), baseHeaders...), tc.taskHeaders...)
				if tc.source != "" {
					headers = append(headers, [2]string{"X-Product", tc.source})
				}
				body := requestBody
				contentType := "application/json"
				if tc.team {
					body = streamingRequestBody
					contentType = "text/event-stream"
				}
				responseHeaders := [][2]string{{":status", "200"}, {"content-type", contentType}, {"x-oneapi-request-id", "vendor42"}}

				// The host emulator supports one plugin context. Replay the same
				// enterprise request through both policies as separate instances.
				if tc.team {
					t.Run("legacy instance", func(t *testing.T) {
						host, started := test.NewTestHost(json.RawMessage(baseConfig + sourceConfig + "}"))
						defer host.Reset()
						require.Equal(t, types.OnPluginStartStatusOK, started)
						id := host.InitializeHttpContext()
						for name, value := range props {
							require.NoError(t, host.SetProperty([]string{name}, []byte(value)))
						}
						require.Equal(t, types.ActionContinue, host.CallOnRequestHeaders(id, headers, false))
						host.CallOnRequestBody(id, []byte(body), true)
						host.CallOnResponseHeaders(id, responseHeaders, false)
						host.CallOnResponseBody(id, []byte("data: "+responseBody+"\n\ndata: [DONE]\n\n"), true)
						require.Nil(t, host.GetSentLocalResponse(id))
						require.Empty(t, host.GetCalloutAttributesFromContext(id))
						host.CompleteHttpContext(id)
						host.Tick()
						require.Empty(t, host.GetCalloutAttributesFromContext(proxytest.PluginContextID))
					})
				}

				host, started := test.NewTestHost(json.RawMessage(baseConfig + sourceConfig + isolatedConfig + "}"))
				defer host.Reset()
				require.Equal(t, types.OnPluginStartStatusOK, started)
				id := host.InitializeHttpContext()
				for name, value := range props {
					require.NoError(t, host.SetProperty([]string{name}, []byte(value)))
				}
				require.Equal(t, types.ActionContinue, host.CallOnRequestHeaders(id, headers, false))
				require.Empty(t, host.GetCalloutAttributesFromContext(id))
				// A later filter may remove or replace either attribution header.
				host.SetHttpRequestHeaders(id, append(baseHeaders, [2]string{WujieTaskID, "7"}, [2]string{"X-Product", "changed"}))
				require.Equal(t, types.ActionPause, host.CallOnRequestBody(id, []byte(body), true))

				pending := func() proxytest.HttpCalloutAttribute {
					calls := host.GetCalloutAttributesFromContext(id)
					require.Len(t, calls, 1)
					return calls[0]
				}
				first := signedMatpoolPayload(t, pending())
				require.NotEmpty(t, first["attempt"])
				want := map[string]any{
					"attempt": first["attempt"], "account": "fixture", "gateway": "123", "business": business,
					"model": "public-model", "upstream": "upstream-model", "key": "fixture-key", "productSource": tc.wantSource,
				}
				if tc.team {
					want["team"] = float64(123)
				}
				if tc.wantTask != "" {
					want["taskId"] = tc.wantTask
				}
				acknowledge := func(paused types.Action) {
					call := pending()
					require.Equal(t, want, signedMatpoolPayload(t, call))
					if tc.team {
						host.CallOnHttpCallResponse(call.CalloutID, [][2]string{{":status", "503"}}, nil, nil)
						require.Equal(t, paused, host.GetCurrentHttpStreamAction(id))
						retry := pending()
						require.NotEqual(t, call.CalloutID, retry.CalloutID)
						require.Equal(t, want, signedMatpoolPayload(t, retry))
						call = retry
					}
					host.CallOnHttpCallResponse(call.CalloutID, [][2]string{{":status", "204"}}, nil, nil)
					require.Equal(t, types.ActionContinue, host.GetCurrentHttpStreamAction(id))
					require.Empty(t, host.GetCalloutAttributesFromContext(id))
				}
				acknowledge(types.ActionPause)

				require.Equal(t, types.HeaderStopAllIterationAndWatermark, host.CallOnResponseHeaders(id, responseHeaders, false))
				delete(want, "key")
				want["status"] = float64(200)
				want["providerRequest"] = "vendor42"
				acknowledge(types.HeaderStopAllIterationAndWatermark)

				if tc.team {
					host.CallOnResponseBody(id, []byte("data: "+responseBody+"\n\n"), false)
					require.Empty(t, host.GetCalloutAttributesFromContext(id))
					host.CallOnResponseBody(id, []byte("data: [DONE]\n\n"), true)
				} else {
					host.CallOnResponseBody(id, []byte(responseBody), true)
				}
				want["finished"] = true
				want["input"], want["output"], want["total"] = float64(10), float64(5), float64(15)
				finish := pending()
				require.Equal(t, want, signedMatpoolPayload(t, finish))
				host.CallOnHttpCallResponse(finish.CalloutID, [][2]string{{":status", "503"}}, nil, nil)
				require.Empty(t, host.GetCalloutAttributesFromContext(id), "completion telemetry does not retry")
				require.Nil(t, host.GetSentLocalResponse(id))
				host.CompleteHttpContext(id)
			})
		}
	})
}

func signedMatpoolPayload(t *testing.T, call proxytest.HttpCalloutAttribute) map[string]any {
	t.Helper()
	require.Equal(t, "outbound|8080||billing.dns", call.Upstream)
	require.Contains(t, call.Headers, [2]string{":method", "POST"})
	require.Contains(t, call.Headers, [2]string{":path", "/internal/model/usage/matpool"})
	require.Contains(t, call.Headers, [2]string{"content-type", "application/json"})
	var raw []byte
	require.NoError(t, json.Unmarshal(call.Body, &raw))
	mac := hmac.New(sha256.New, []byte(matpoolFixtureSigningKey))
	mac.Write(raw)
	require.Contains(t, call.Headers, [2]string{"x-receipt-signature", hex.EncodeToString(mac.Sum(nil))})
	var event map[string]any
	require.NoError(t, json.Unmarshal(raw, &event))
	require.IsType(t, float64(0), event["timestamp"])
	require.Positive(t, event["timestamp"])
	delete(event, "timestamp")
	return event
}
