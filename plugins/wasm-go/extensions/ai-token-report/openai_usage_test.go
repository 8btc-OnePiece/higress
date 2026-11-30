package main

import (
	"github.com/higress-group/wasm-go/pkg/tokenusage"
	"testing"
)

func TestFragmentedWorkbenchUsage(t *testing.T) {
	stream := usageStream{}
	input := "event: response.completed\r\ndata: " + `{"type":"response.completed","response":{"usage":{"input_tokens":12,"output_tokens":3,"total_tokens":15,"input_tokens_details":{"cached_tokens":4}}}}` + "\r\n\r\ndata: [DONE]\n\n"
	var calls int
	for i := range len(input) {
		stream.feed([]byte(input[i:i+1]), i == len(input)-1, func(u tokenusage.TokenUsage) {
			calls++
			if u.InputToken != 12 || u.OutputToken != 3 || u.TotalToken != 15 || u.InputTokenDetails["cached_tokens"] != 4 {
				t.Fatal(u)
			}
		})
	}
	if calls != 1 {
		t.Fatal(calls)
	}
	if _, ok := openAIUsage([]byte(`{"usage":{}}`)); ok {
		t.Fatal("missing counters")
	}
	if _, ok := openAIUsage([]byte(`{"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`)); !ok {
		t.Fatal("explicit zero lost")
	}
}

func TestPrettyJSONAcrossBodyCallbacks(t *testing.T) {
	var stream usageStream
	var reports []tokenusage.TokenUsage
	chunks := []string{"  {\n", `"usage":{"prompt_tokens":1,`, "\n", `"completion_tokens":2,"total_tokens":3}}`}
	for i, chunk := range chunks {
		stream.feed([]byte(chunk), i == len(chunks)-1, func(u tokenusage.TokenUsage) { reports = append(reports, u) })
	}
	if len(reports) != 1 || reports[0].TotalToken != 3 {
		t.Fatal(reports)
	}
}
