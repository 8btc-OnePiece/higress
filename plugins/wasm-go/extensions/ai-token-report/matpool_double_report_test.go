package main

import (
	"encoding/json"
	"testing"

	"github.com/higress-group/wasm-go/pkg/test"
	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm/types"
	"github.com/stretchr/testify/require"
)

// 通用（无 matpool 配置）上报实例遇到矩池请求必须保持静默：
// 矩池消费由带 matpool 配置的实例登记结算，再走默认上报会双重扣费（OPE-12886）。
func TestLegacyInstanceSkipsMatpoolRequests(t *testing.T) {
	test.RunTest(t, func(t *testing.T) {
		host, started := test.NewTestHost(json.RawMessage(`{"reportApiUrl":"https://billing.test/usage","reportServiceName":"billing"}`))
		defer host.Reset()
		require.Equal(t, types.OnPluginStartStatusOK, started)
		id := host.InitializeHttpContext()
		for k, v := range map[string]string{"billingProviderId": "matpool", "providerType": "openai", "requestModel": "gpt-6-astra"} {
			require.NoError(t, host.SetProperty([]string{"wasm." + k}, []byte(v)))
		}
		action := host.CallOnRequestHeaders(id, [][2]string{{":authority", "model.test"}, {":method", "POST"}, {":path", "/v1-ent/v1/chat/completions"}, {"content-type", "application/json"}, {"x-original-api-key", "enterprise-key"}}, false)
		require.Equal(t, types.ActionContinue, action)
		require.Nil(t, host.GetSentLocalResponse(id), "通用实例不得拒绝矩池请求")
		host.CallOnRequestBody(id, []byte(`{"model":"GPT-6-Astra","messages":[{"role":"user","content":"hi"}]}`), true)
		host.CallOnResponseHeaders(id, [][2]string{{":status", "200"}, {"content-type", "application/json"}}, false)
		host.CallOnResponseBody(id, []byte(`{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`), true)
		require.Empty(t, host.GetCalloutAttributesFromContext(id), "通用实例不得上报矩池消费")
		host.CompleteHttpContext(id)
	})
}

// 矩池实例遇到非矩池请求仍然快速失败（保持 8942a38 的 fail-closed 准入语义）。
func TestMatpoolInstanceRejectsNonMatpoolRequests(t *testing.T) {
	test.RunTest(t, func(t *testing.T) {
		host, started := test.NewTestHost(json.RawMessage(`{"reportApiUrl":"https://billing.test/usage","teamReportService":"billing.dns","matpool":{"accountRef":"fixture","signingKey":"00000000000000000000000000000000"}}`))
		defer host.Reset()
		require.Equal(t, types.OnPluginStartStatusOK, started)
		id := host.InitializeHttpContext()
		for k, v := range map[string]string{"billingProviderId": "tuzi-default", "providerType": "openai", "requestModel": "gpt-6-astra"} {
			require.NoError(t, host.SetProperty([]string{"wasm." + k}, []byte(v)))
		}
		action := host.CallOnRequestHeaders(id, [][2]string{{":authority", "model.test"}, {":method", "POST"}, {":path", "/v1/chat/completions"}, {"content-type", "application/json"}}, false)
		require.Equal(t, types.HeaderStopAllIterationAndWatermark, action)
		sent := host.GetSentLocalResponse(id)
		require.NotNil(t, sent)
		require.Equal(t, uint32(503), sent.StatusCode)
		require.Empty(t, host.GetCalloutAttributesFromContext(id))
		host.CompleteHttpContext(id)
	})
}
