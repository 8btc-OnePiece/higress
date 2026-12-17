package main

import (
	"strings"
	"testing"

	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm/types"
	"github.com/higress-group/wasm-go/pkg/test"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestToolProtocolRoundTrip(t *testing.T) {
	test.RunTest(t, func(t *testing.T) {
		for _, provider := range []string{"claude", "openai", "deepseek", "deepseek-messages"} {
			t.Run(provider, func(t *testing.T) {
				host, ok := test.NewTestHost([]byte(`{"provider":{"type":"` + strings.TrimSuffix(provider, "-messages") + `","apiTokens":["test-only"]}}`))
				defer host.Reset()
				require.Equal(t, types.OnPluginStartStatusOK, ok)
				path := "/v1/responses"
				request := `{"model":"test-model","input":"check","tools":[{"type":"namespace","name":"mcp__ci","tools":[{"type":"function","name":"search_tools","description":"Search CI tools","parameters":{"type":"object","properties":{"query":{"type":"string"}}}}]}]}`
				if provider == "deepseek-messages" {
					path = "/v1/messages"
					request = `{"model":"test-model","max_tokens":256,"messages":[{"role":"user","content":"check"}],"tools":[{"name":"search_tools","input_schema":{"type":"object"}}]}`
				}
				host.CallOnHttpRequestHeaders([][2]string{{":authority", "example.com"}, {":path", path}, {":method", "POST"}, {"content-type", "application/json"}})
				host.CallOnHttpRequestBody([]byte(request))
				req := gjson.ParseBytes(host.GetRequestBody())
				outPath, _ := test.GetHeaderValue(host.GetRequestHeaders(), ":path")
				tool := req.Get("tools.0.name").String()
				if provider == "deepseek" {
					tool = req.Get("tools.0.function.name").String()
				}
				if provider == "openai" {
					tool = req.Get("tools.0.tools.0.name").String()
				}
				require.NotEmpty(t, tool)
				require.Equal(t, map[string]string{"claude": "/v1/messages", "openai": "/v1/responses", "deepseek": "/v1/chat/completions", "deepseek-messages": "/anthropic/v1/messages"}[provider], outPath)
				require.NoError(t, host.SetProperty([]string{"response", "code_details"}, []byte("via_upstream")))
				host.CallOnHttpResponseHeaders([][2]string{{":status", "200"}, {"content-type", "application/json"}})
				reply := `{"id":"msg_1","type":"message","role":"assistant","model":"test-model","content":[{"type":"tool_use","id":"toolu_1","name":"` + tool + `","input":{"query":"build"}}],"stop_reason":"tool_use","usage":{"input_tokens":20,"output_tokens":10}}`
				if provider == "deepseek" {
					reply = `{"id":"r","model":"test-model","choices":[{"message":{"role":"assistant","tool_calls":[{"id":"call1","type":"function","function":{"name":"mcp__ci__search_tools","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`
				}
				if provider == "openai" {
					reply = `{"id":"resp_1","model":"test-model","output":[{"type":"function_call","namespace":"mcp__ci","name":"search_tools","call_id":"call1","arguments":"{}"}]}`
				}
				host.CallOnHttpResponseBody([]byte(reply))
				out := gjson.ParseBytes(host.GetResponseBody())
				if provider == "deepseek-messages" {
					require.Equal(t, "tool_use", out.Get("content.0.type").String())
					return
				}
				item := out.Get("output.0")
				require.Equal(t, "function_call", item.Get("type").String(), out.Raw)
				require.Equal(t, "search_tools", item.Get("name").String())
				require.Equal(t, "mcp__ci", item.Get("namespace").String())
				if provider == "claude" {
					require.Equal(t, "toolu_1", item.Get("call_id").String())
					require.JSONEq(t, `{"query":"build"}`, item.Get("arguments").String())
				}
			})
		}
	})
}

func TestClaudeToolStreaming(t *testing.T) {
	test.RunTest(t, func(t *testing.T) {
		for _, scenario := range []string{"complete", "truncated", "missing_message_stop"} {
			t.Run(scenario, func(t *testing.T) {
				host, ok := test.NewTestHost([]byte(`{"provider":{"type":"claude","apiTokens":["test-only"]}}`))
				defer host.Reset()
				require.Equal(t, types.OnPluginStartStatusOK, ok)
				host.CallOnHttpRequestHeaders([][2]string{{":authority", "example.com"}, {":path", "/v1/responses"}, {":method", "POST"}, {"content-type", "application/json"}})
				host.CallOnHttpRequestBody([]byte(`{"model":"test-model","input":"check","stream":true,"tools":[{"type":"namespace","name":"mcp__ci","tools":[{"type":"function","name":"search_tools","description":"Search CI tools","parameters":{"type":"object","properties":{"query":{"type":"string"}}}}]}]}`))
				require.Equal(t, "mcp__ci__search_tools", gjson.GetBytes(host.GetRequestBody(), "tools.0.name").String())
				require.NoError(t, host.SetProperty([]string{"response", "code_details"}, []byte("via_upstream")))
				host.CallOnHttpResponseHeaders([][2]string{{":status", "200"}, {"content-type", "text/event-stream"}})
				msgs := []string{
					`{"type":"message_start","message":{"type":"message","role":"assistant","id":"msg_1","model":"test-model","content":[],"usage":{"input_tokens":20,"output_tokens":1}}}`,
					`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"mcp__ci__search_tools","input":{}}}`,
					`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"query\":"}}`,
					`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"\"build\"}"}}`,
					`{"type":"content_block_stop","index":0}`,
					`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_2","name":"mcp__ci__search_tools","input":{}}}`,
					`{"type":"content_block_stop","index":1}`,
					`{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":10}}`,
					`{"type":"message_stop"}`,
				}
				switch scenario {
				case "truncated":
					msgs = msgs[:3]
				case "missing_message_stop":
					msgs = msgs[:len(msgs)-1]
				}
				var out strings.Builder
				for i, msg := range msgs {
					require.True(t, gjson.Valid(msg))
					chunk := "event: " + gjson.Get(msg, "type").String() + "\ndata: " + msg + "\n\n"
					split := len(chunk) / 2
					host.CallOnHttpStreamingResponseBody([]byte(chunk[:split]), false)
					out.Write(host.GetResponseBody())
					host.CallOnHttpStreamingResponseBody([]byte(chunk[split:]), i == len(msgs)-1)
					out.Write(host.GetResponseBody())
				}

				result := out.String()
				if scenario != "complete" {
					require.Contains(t, result, "response.created")
					require.NotContains(t, result, "response.completed")
					require.NotContains(t, result, "response.function_call_arguments.done")
					return
				}
				require.Contains(t, result, "response.function_call_arguments.done")
				require.Equal(t, 1, strings.Count(result, "event: response.completed"))
				for _, line := range strings.Split(result, "\n") {
					if strings.HasPrefix(line, "data: ") {
						e := gjson.Parse(strings.TrimPrefix(line, "data: "))
						if e.Get("type").String() == "response.completed" {
							require.Equal(t, int64(30), e.Get("response.usage.total_tokens").Int())
							require.Equal(t, "toolu_2", e.Get("response.output.1.call_id").String())
							require.JSONEq(t, "{}", e.Get("response.output.1.arguments").String())
							item := e.Get("response.output.0")
							require.Equal(t, "toolu_1", item.Get("call_id").String())
							require.Equal(t, "mcp__ci", item.Get("namespace").String())
							require.Equal(t, "search_tools", item.Get("name").String())
							require.JSONEq(t, `{"query":"build"}`, item.Get("arguments").String())
							return
						}
					}
				}
				t.Fatal("missing completed event")
			})
		}
	})
}

func TestClaudeToolHistory(t *testing.T) {
	test.RunTest(t, func(t *testing.T) {
		host, status := test.NewTestHost([]byte(`{"provider":{"type":"claude","apiTokens":["test-only"]}}`))
		defer host.Reset()
		require.Equal(t, types.OnPluginStartStatusOK, status)
		host.CallOnHttpRequestHeaders([][2]string{{":authority", "example.com"}, {":path", "/v1/responses"}, {":method", "POST"}, {"content-type", "application/json"}})
		host.CallOnHttpRequestBody([]byte(`{"model":"test-model","input":[{"type":"message","role":"user","content":"check"},{"type":"function_call","call_id":"a","namespace":"mcp__ci","name":"search_tools","arguments":"{}"},{"type":"function_call","call_id":"b","namespace":"mcp__ci","name":"search_tools","arguments":"{\"query\":\"build\"}"},{"type":"function_call_output","call_id":"b","output":"ok"},{"type":"function_call_output","call_id":"a","output":"done"}],"tools":[{"type":"namespace","name":"mcp__ci","tools":[{"type":"function","name":"search_tools","parameters":{"type":"object"}}]}]}`))
		messages := gjson.GetBytes(host.GetRequestBody(), "messages")
		require.JSONEq(t, `{"role":"assistant","content":[{"type":"tool_use","id":"a","name":"mcp__ci__search_tools","input":{}},{"type":"tool_use","id":"b","name":"mcp__ci__search_tools","input":{"query":"build"}}]}`, messages.Get("1").Raw)
		require.JSONEq(t, `{"role":"user","content":[{"type":"tool_result","tool_use_id":"b","content":"ok"},{"type":"tool_result","tool_use_id":"a","content":"done"}]}`, messages.Get("2").Raw)
	})
}
