package main

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/higress-group/wasm-go/pkg/tokenusage"
)

// An SSE event may span transport chunks. Drop an oversized event as a unit,
// then resume at the next event boundary. Never retain a whole completion stream.
const maxUsageEvent = 2 << 20

type usageStream struct {
	line, data          []byte
	plainJSON           bool
	skipLine, skipEvent bool
}

func (s *usageStream) feed(chunk []byte, end bool, record func(tokenusage.TokenUsage)) {
	for len(chunk) > 0 {
		line, rest, newline := bytes.Cut(chunk, []byte{'\n'})
		if !s.skipLine {
			if len(s.line)+len(line) > maxUsageEvent {
				s.skipLine, s.skipEvent = true, true
				s.line, s.data = nil, nil
			} else {
				s.line = append(s.line, line...)
			}
		}
		if !newline {
			break
		}
		s.finishLine(record)
		chunk = rest
	}
	if end {
		s.finishLine(record)
		s.flush(record)
	}
}

func (s *usageStream) finishLine(record func(tokenusage.TokenUsage)) {
	line := bytes.TrimSuffix(s.line, []byte{'\r'})
	if !s.skipLine {
		if s.plainJSON || bytes.HasPrefix(bytes.TrimSpace(line), []byte("{")) {
			s.plainJSON = true
			if !s.skipEvent && len(s.data)+len(line)+1 <= maxUsageEvent {
				s.data = append(s.data, line...)
				s.data = append(s.data, '\n')
			} else {
				s.skipEvent = true
				s.data = nil
			}
		} else if len(line) == 0 {
			s.flush(record)
		} else if data, ok := bytes.CutPrefix(line, []byte("data:")); ok && !s.skipEvent {
			if len(s.data)+len(data)+1 > maxUsageEvent {
				s.skipEvent = true
				s.data = nil
			} else {
				s.data = append(s.data, data...)
				s.data = append(s.data, '\n')
			}
		}
	}
	s.line = nil
	s.skipLine = false
}

func (s *usageStream) flush(record func(tokenusage.TokenUsage)) {
	if !s.skipEvent {
		if u, ok := openAIUsage(s.data); ok {
			record(u)
		}
	}
	s.data = nil
	s.skipEvent = false
}

type openAICounters struct {
	Input             *int64           `json:"input_tokens"`
	Output            *int64           `json:"output_tokens"`
	Prompt            *int64           `json:"prompt_tokens"`
	Completion        *int64           `json:"completion_tokens"`
	Total             *int64           `json:"total_tokens"`
	InputDetails      map[string]int64 `json:"input_tokens_details"`
	OutputDetails     map[string]int64 `json:"output_tokens_details"`
	PromptDetails     map[string]int64 `json:"prompt_tokens_details"`
	CompletionDetails map[string]int64 `json:"completion_tokens_details"`
}

func openAIUsage(data []byte) (tokenusage.TokenUsage, bool) {
	var u tokenusage.TokenUsage
	if !bytes.Contains(data, []byte(`"usage"`)) {
		return u, false
	}
	var msg struct {
		Type     string          `json:"type"`
		Model    string          `json:"model"`
		Usage    *openAICounters `json:"usage"`
		Response *struct {
			Usage *openAICounters `json:"usage"`
			Model string          `json:"model"`
		} `json:"response"`
	}
	if json.Unmarshal(data, &msg) != nil {
		return u, false
	}
	c, model := msg.Usage, msg.Model
	if msg.Response != nil {
		if msg.Type != "response.completed" && msg.Type != "response.incomplete" {
			return u, false
		}
		c, model = msg.Response.Usage, msg.Response.Model
	}
	if c == nil || c.Total == nil || *c.Total < 0 {
		return u, false
	}
	// Some chat providers emit zero-valued Responses counters alongside actual chat usage.
	zeroPlaceholders := c.Input != nil && c.Output != nil && *c.Input == 0 && *c.Output == 0 && *c.Total > 0 &&
		c.Prompt != nil && c.Completion != nil && *c.Prompt >= 0 && *c.Completion >= 0 && *c.Prompt == *c.Total-*c.Completion
	if (c.Input == nil && c.Output == nil) || zeroPlaceholders {
		c.Input, c.Output = c.Prompt, c.Completion
		c.InputDetails, c.OutputDetails = c.PromptDetails, c.CompletionDetails
	}
	if c.Input == nil || c.Output == nil || *c.Input < 0 || *c.Output < 0 {
		return u, false
	}
	u.InputToken, u.OutputToken, u.TotalToken = *c.Input, *c.Output, *c.Total
	u.InputTokenDetails, u.OutputTokenDetails, u.Model = c.InputDetails, c.OutputDetails, model
	return u, true
}

func measuredOpenAIPath(path string) bool {
	path, _, _ = strings.Cut(path, "?")
	return strings.HasSuffix(path, "/v1/responses") || strings.HasSuffix(path, "/v1/chat/completions") || path == "/v1-ent/responses" || path == "/v1-ent/chat/completions"
}
