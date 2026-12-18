package main

import (
	"encoding/json"
	"testing"

	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm/types"
	"github.com/higress-group/wasm-go/pkg/test"
	"github.com/stretchr/testify/require"
)

func TestMatpoolFirstHeader(t *testing.T) {
	test.RunTest(t, func(t *testing.T) {
		host, started := test.NewTestHost(json.RawMessage(`{"reportApiUrl":"https://billing.test/usage","teamReportService":"billing.dns","matpool":{"accountRef":"fixture","signingKey":"00000000000000000000000000000000"}}`))
		defer host.Reset()
		require.Equal(t, types.OnPluginStartStatusOK, started)
		id := host.InitializeHttpContext()
		for k, v := range map[string]string{"billingProviderId": "matpool", "providerType": "openai", "teamId": "123", "requestModel": "external"} {
			require.NoError(t, host.SetProperty([]string{"wasm." + k}, []byte(v)))
		}
		host.CallOnRequestHeaders(id, [][2]string{{":authority", "model.test"}, {":method", "POST"}, {":path", "/v1/chat/completions"}, {"content-type", "application/json"}, {"x-original-api-key", "fixture"}, {"x-request-id", "gateway"}, {"request-id", "business"}}, false)
		host.CallOnRequestBody(id, []byte(`{"model":"internal","stream":true}`), true)
		calls := host.GetCalloutAttributesFromContext(id)
		require.Len(t, calls, 1)
		var first, second matpoolEvent
		var raw []byte
		require.NoError(t, json.Unmarshal(calls[0].Body, &raw))
		require.NoError(t, json.Unmarshal(raw, &first))
		require.Equal(t, "business", first.Business)
		require.Equal(t, int64(123), first.Team)
		host.CallOnHttpCallResponse(calls[len(calls)-1].CalloutID, [][2]string{{":status", "204"}}, nil, nil)
		host.CallOnResponseHeaders(id, [][2]string{{":status", "200"}, {"content-type", "text/event-stream"}, {"x-oneapi-request-id", "vendor42"}}, false)
		calls = host.GetCalloutAttributesFromContext(id)
		require.NotEmpty(t, calls)
		require.NoError(t, json.Unmarshal(calls[len(calls)-1].Body, &raw))
		require.NoError(t, json.Unmarshal(raw, &second))
		require.Equal(t, first.Attempt, second.Attempt)
		require.Equal(t, "vendor42", second.ProviderRequest)
		require.Empty(t, second.Key)
		host.CallOnHttpCallResponse(calls[len(calls)-1].CalloutID, [][2]string{{":status", "204"}}, nil, nil)
		host.CompleteHttpContext(id)
	})
}
