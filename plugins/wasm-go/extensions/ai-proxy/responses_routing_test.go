package main

import (
	"testing"

	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm/types"
	"github.com/higress-group/wasm-go/pkg/test"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestResponsesToolRouting(t *testing.T) {
	test.RunTest(t, func(t *testing.T) {
		for _, providerType := range []string{"deepseek", "openai"} {
			t.Run(providerType, func(t *testing.T) {
				host, status := test.NewTestHost([]byte(`{"provider":{"type":"` + providerType + `","apiTokens":["test-only"]}}`))
				defer host.Reset()
				require.Equal(t, types.OnPluginStartStatusOK, status)
				host.CallOnHttpRequestHeaders([][2]string{{":authority", "example.com"}, {":path", "/v1/responses"}, {":method", "POST"}, {"content-type", "application/json"}})
				host.CallOnHttpRequestBody([]byte(`{"model":"test-model","input":"check","tools":[{"type":"namespace","name":"mcp__ci","tools":[{"type":"function","name":"search_tools"}]}]}`))
				req := gjson.ParseBytes(host.GetRequestBody())
				if providerType == "openai" {
					require.Equal(t, "namespace", req.Get("tools.0.type").String())
					require.Equal(t, "search_tools", req.Get("tools.0.tools.0.name").String())
					return
				}
				require.Equal(t, "mcp__ci__search_tools", req.Get("tools.0.function.name").String())
				require.NoError(t, host.SetProperty([]string{"response", "code_details"}, []byte("via_upstream")))
				host.CallOnHttpResponseHeaders([][2]string{{":status", "200"}, {"content-type", "application/json"}})
				host.CallOnHttpResponseBody([]byte(`{"id":"r","choices":[{"message":{"role":"assistant","tool_calls":[{"id":"call1","type":"function","function":{"name":"mcp__ci__search_tools","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`))
				item := gjson.GetBytes(host.GetResponseBody(), "output.0")
				require.Equal(t, "mcp__ci", item.Get("namespace").String())
				require.Equal(t, "search_tools", item.Get("name").String())
				require.Equal(t, "call1", item.Get("call_id").String())
			})
		}
	})
}
