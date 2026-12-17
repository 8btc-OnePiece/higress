package provider

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

const codexNamespaceRequest = `{
 "model":"deepseek-v4-flash", "stream":true,
 "tools":[
  {"type":"function","name":"list_mcp_resources"},
  {"type":"namespace","name":"mcp__verify_ci","tools":[
   {"type":"function","name":"search_tools","description":"Find tools","parameters":{"type":"object","required":["query"]},"strict":true},
   {"type":"function","name":"call_tool","parameters":{"type":"object"}}
  ]}
 ],
 "input":[
  {"type":"message","role":"user","content":"check build 28147"},
  {"type":"function_call","namespace":"mcp__verify_ci","name":"search_tools","call_id":"s1","arguments":"{}"},
  {"type":"function_call_output","call_id":"s1","output":"match"}
 ],
 "tool_choice":{"type":"function","namespace":"mcp__verify_ci","name":"call_tool"}
}`

func TestCodexNamespaceDeclarationAndReplay(t *testing.T) {
	out, err := new(ResponsesBridge).ConvertResponsesRequestToChat([]byte(codexNamespaceRequest))
	if err != nil {
		t.Fatal(err)
	}
	req := gjson.ParseBytes(out)
	for path, want := range map[string]string{
		"tools.#": "3", "tools.0.function.name": "list_mcp_resources",
		"tools.1.function.name":        "mcp__verify_ci__search_tools",
		"tools.1.function.description": "Find tools", "tools.1.function.parameters.required.0": "query",
		"tools.2.function.name":                 "mcp__verify_ci__call_tool",
		"messages.1.tool_calls.0.function.name": "mcp__verify_ci__search_tools",
		"messages.1.tool_calls.0.id":            "s1", "messages.2.tool_call_id": "s1",
		"tool_choice.function.name": "mcp__verify_ci__call_tool", "stream_options.include_usage": "true",
	} {
		if got := req.Get(path).String(); got != want {
			t.Errorf("%s: got %q, want %q", path, got, want)
		}
	}
	if req.Get("tools.1.function.strict").Exists() || !req.Get("messages.1.reasoning_content").Exists() {
		t.Fatal("chat constraints lost")
	}
}

func TestNamespaceCollisionAndIsolation(t *testing.T) {
	long := strings.Repeat("long", 20)
	req := fmt.Sprintf(`{"input":"hi","tools":[
   {"type":"namespace","name":"a__b","tools":[{"type":"function","name":"c"}]},
   {"type":"namespace","name":"a","tools":[{"type":"function","name":"b__c"}]},
   {"type":"function","name":"a__b__c"},
   {"type":"namespace","name":"other","tools":[{"type":"function","name":"c"}]},
   {"type":"namespace","name":"%s","tools":[{"type":"function","name":"check.test"}]}
 ]}`, long)
	b := new(ResponsesBridge)
	out, err := b.ConvertResponsesRequestToChat([]byte(req))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for i, want := range [][2]string{{"a__b", "c"}, {"a", "b__c"}, {"", "a__b__c"}, {"other", "c"}, {long, "check.test"}} {
		alias := gjson.GetBytes(out, fmt.Sprintf("tools.%d.function.name", i)).String()
		if !regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`).MatchString(alias) || seen[alias] || i == 2 && alias != "a__b__c" {
			t.Fatalf("bad alias: %q", alias)
		}
		seen[alias] = true
		data := []byte(fmt.Sprintf(`{"id":"r1","choices":[{"message":{"tool_calls":[{"id":"c1","function":{"name":%q,"arguments":"{}"}}]}}]}`, alias))
		converted, err := b.ConvertChatResponseToResponses(data)
		if err != nil {
			t.Fatal(err)
		}
		item := gjson.GetBytes(converted, "output.0")
		if item.Get("namespace").String() != want[0] || item.Get("name").String() != want[1] || item.Get("call_id").String() != "c1" || item.Get("arguments").String() != "{}" || (want[0] == "" && item.Get("namespace").Exists()) {
			t.Fatalf("bad round trip: %s", item.Raw)
		}
		other, err := new(ResponsesBridge).ConvertChatResponseToResponses(data)
		if err != nil || gjson.GetBytes(other, "output.0.namespace").Exists() || gjson.GetBytes(other, "output.0.name").String() != alias {
			t.Fatal("namespace leaked between requests")
		}
	}
}

func TestNamespaceStream(t *testing.T) {
	b := new(ResponsesBridge)
	if _, err := b.ConvertResponsesRequestToChat([]byte(codexNamespaceRequest)); err != nil {
		t.Fatal(err)
	}
	c := b.NewChatToResponsesStreamConverter()
	raw := `data: {"id":"a","choices":[{"delta":{"tool_calls":[{"index":0,"id":"search","function":{"name":"mcp__verify_ci__search_tools","arguments":"{"}},{"index":1,"id":"regular","function":{"name":"list_mcp_resources","arguments":"{}"}}]}}]}

data: {"id":"a","choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"query\":\"build\"}"}}]},"finish_reason":"tool_calls"}]}

data: {"id":"a","choices":[],"usage":{"prompt_tokens":13,"completion_tokens":8,"total_tokens":21}}

data: [DONE]

`
	var wire []byte
	for pos := 0; pos < len(raw); pos += 17 {
		end := min(pos+17, len(raw))
		part, err := c.ProcessChunk([]byte(raw[pos:end]), end == len(raw))
		if err != nil {
			t.Fatal(err)
		}
		wire = append(wire, part...)
	}
	var items []gjson.Result
	for _, ev := range parseSSE(t, wire) {
		switch ev.Get("type").String() {
		case "response.output_item.added", "response.output_item.done":
			items = append(items, ev.Get("item"))
		case "response.completed":
			if ev.Get("response.usage.total_tokens").Int() != 21 {
				t.Fatal("lost usage")
			}
			items = append(items, ev.Get("response.output").Array()...)
		}
	}
	if len(items) != 6 {
		t.Fatal("missing call events")
	}
	for i, item := range items {
		if i%2 == 0 {
			if item.Get("call_id").String() != "search" || item.Get("name").String() != "search_tools" || item.Get("namespace").String() != "mcp__verify_ci" || i >= 2 && item.Get("arguments").String() != `{"query":"build"}` {
				t.Fatal(item.Raw)
			}
		} else if item.Get("name").String() != "list_mcp_resources" || item.Get("namespace").Exists() || item.Get("call_id").String() != "regular" {
			t.Fatal(item.Raw)
		}
	}
}

func TestNamespaceReplayDoesNotRedeclareRemovedTools(t *testing.T) {
	body := strings.Replace(codexNamespaceRequest, `"namespace":"mcp__verify_ci"`, `"namespace":"old"`, 1)
	b := new(ResponsesBridge)
	out, err := b.ConvertResponsesRequestToChat([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if gjson.GetBytes(out, "messages.1.tool_calls.0.function.name").String() != "old__search_tools" || strings.Contains(gjson.GetBytes(out, "tools").Raw, "old__search_tools") {
		t.Fatalf("bad history: %s", out)
	}
	reply, err := b.ConvertChatResponseToResponses([]byte(`{"id":"r","choices":[{"message":{"tool_calls":[{"id":"s","function":{"name":"old__search_tools","arguments":"{}"}}]}}]}`))
	if err != nil || gjson.GetBytes(reply, "output.0.namespace").Exists() {
		t.Fatal("history created a new binding")
	}
	invalid := strings.Replace(body, `"namespace":"mcp__verify_ci","name":"call_tool"`, `"namespace":"old","name":"search_tools"`, 1)
	if _, err := new(ResponsesBridge).ConvertResponsesRequestToChat([]byte(invalid)); err == nil {
		t.Error("undeclared tool choice accepted")
	}
}
