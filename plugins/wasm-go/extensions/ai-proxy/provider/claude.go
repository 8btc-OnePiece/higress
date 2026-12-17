package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/alibaba/higress/plugins/wasm-go/extensions/ai-proxy/util"
	"github.com/higress-group/proxy-wasm-go-sdk/proxywasm/types"
	"github.com/higress-group/wasm-go/pkg/log"
	"github.com/higress-group/wasm-go/pkg/wrapper"
)

// claudeProvider is the provider for Claude service.
const (
	claudeDomain           = "api.anthropic.com"
	claudeDefaultVersion   = "2023-06-01"
	claudeDefaultMaxTokens = 4096
)

type claudeProviderInitializer struct{}

type claudeTool struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description,omitempty"`
	InputSchema map[string]interface{} `json:"input_schema,omitempty"`
}

type claudeToolChoice struct {
	Type                   string `json:"type"`
	Name                   string `json:"name,omitempty"`
	DisableParallelToolUse bool   `json:"disable_parallel_tool_use,omitempty"`
}

type claudeChatMessage struct {
	Role    string                     `json:"role"`
	Content claudeChatMessageContentWr `json:"content"`
}

// claudeChatMessageContentWr wraps the content to handle both string and array formats
type claudeChatMessageContentWr struct {
	// StringValue holds simple text content
	StringValue string
	// ArrayValue holds multi-modal content
	ArrayValue []claudeChatMessageContent
	// IsString indicates whether this is a simple string or array
	IsString bool
}

type claudeChatMessageContentSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
	Url       string `json:"url,omitempty"`
	FileId    string `json:"file_id,omitempty"`
}

type claudeChatMessageContent struct {
	Type         string                          `json:"type"`
	Text         string                          `json:"text,omitempty"`
	Source       *claudeChatMessageContentSource `json:"source,omitempty"`
	CacheControl map[string]interface{}          `json:"cache_control,omitempty"`
	// Tool use fields
	Id    string                 `json:"id,omitempty"`   // For tool_use
	Name  string                 `json:"name,omitempty"` // For tool_use
	Input map[string]interface{} `json:"input,omitzero"` // For tool_use
	// Tool result fields
	ToolUseId string                     `json:"tool_use_id,omitempty"` // For tool_result
	Content   claudeChatMessageContentWr `json:"content,omitzero"`      // For tool_result - can be string or array
}

// UnmarshalJSON implements custom JSON unmarshaling for claudeChatMessageContentWr
func (ccw *claudeChatMessageContentWr) UnmarshalJSON(data []byte) error {
	// Try to unmarshal as string first
	var stringValue string
	if err := json.Unmarshal(data, &stringValue); err == nil {
		ccw.StringValue = stringValue
		ccw.IsString = true
		return nil
	}

	// Try to unmarshal as array of content blocks
	var arrayValue []claudeChatMessageContent
	if err := json.Unmarshal(data, &arrayValue); err == nil {
		ccw.ArrayValue = arrayValue
		ccw.IsString = false
		return nil
	} else {
		log.Errorf("claude chat message unmarshal failed, data:%s, err:%v", data, err)
	}

	return fmt.Errorf("content field must be either a string or an array of content blocks")
}

// MarshalJSON implements custom JSON marshaling for claudeChatMessageContentWr
func (ccw claudeChatMessageContentWr) MarshalJSON() ([]byte, error) {
	if ccw.IsString {
		return json.Marshal(ccw.StringValue)
	}
	return json.Marshal(ccw.ArrayValue)
}

// GetStringValue returns the string representation if it's a string, or concatenated text from array blocks
func (ccw claudeChatMessageContentWr) GetStringValue() string {
	if ccw.IsString {
		return ccw.StringValue
	}
	// If it's an array, concatenate text content from all blocks
	var parts []string
	for _, block := range ccw.ArrayValue {
		if block.Text != "" {
			parts = append(parts, block.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// GetArrayValue returns the array representation if it's an array, empty slice otherwise
func (ccw claudeChatMessageContentWr) GetArrayValue() []claudeChatMessageContent {
	if !ccw.IsString {
		return ccw.ArrayValue
	}
	return nil
}

// NewStringContent creates a new wrapper for string content
func NewStringContent(content string) claudeChatMessageContentWr {
	return claudeChatMessageContentWr{
		StringValue: content,
		IsString:    true,
	}
}

// NewArrayContent creates a new wrapper for array content
func NewArrayContent(content []claudeChatMessageContent) claudeChatMessageContentWr {
	return claudeChatMessageContentWr{
		ArrayValue: content,
		IsString:   false,
	}
}

// claudeSystemPrompt represents the system field which can be either a string or an array of text blocks
type claudeSystemPrompt struct {
	// Will be set to the string value if system is a simple string
	StringValue string
	// Will be set to the array value if system is an array of text blocks
	ArrayValue []claudeChatMessageContent
	// Indicates which type this represents
	IsArray bool
}

// UnmarshalJSON implements custom JSON unmarshaling for claudeSystemPrompt
func (csp *claudeSystemPrompt) UnmarshalJSON(data []byte) error {
	// Try to unmarshal as string first
	var stringValue string
	if err := json.Unmarshal(data, &stringValue); err == nil {
		csp.StringValue = stringValue
		csp.IsArray = false
		return nil
	}

	// Try to unmarshal as array of text blocks
	var arrayValue []claudeChatMessageContent
	if err := json.Unmarshal(data, &arrayValue); err == nil {
		csp.ArrayValue = arrayValue
		csp.IsArray = true
		return nil
	}

	return fmt.Errorf("system field must be either a string or an array of text blocks")
}

// MarshalJSON implements custom JSON marshaling for claudeSystemPrompt
func (csp claudeSystemPrompt) MarshalJSON() ([]byte, error) {
	if csp.IsArray {
		return json.Marshal(csp.ArrayValue)
	}
	return json.Marshal(csp.StringValue)
}

// String returns the string representation of the system prompt
func (csp claudeSystemPrompt) String() string {
	if csp.IsArray {
		// Concatenate all text blocks
		var parts []string
		for _, block := range csp.ArrayValue {
			if block.Text != "" {
				parts = append(parts, block.Text)
			}
		}
		return strings.Join(parts, "\n")
	}
	return csp.StringValue
}

// claudeThinkingConfig represents the thinking configuration for Claude
type claudeThinkingConfig struct {
	Type         string `json:"type"`
	BudgetTokens int    `json:"budget_tokens,omitempty"`
}

type claudeTextGenRequest struct {
	Model            string                `json:"model,omitempty"`
	Messages         []claudeChatMessage   `json:"messages"`
	System           *claudeSystemPrompt   `json:"system,omitempty"`
	MaxTokens        int                   `json:"max_tokens,omitempty"`
	StopSequences    []string              `json:"stop_sequences,omitempty"`
	Stream           bool                  `json:"stream,omitempty"`
	Temperature      float64               `json:"temperature,omitempty"`
	TopP             float64               `json:"top_p,omitempty"`
	TopK             int                   `json:"top_k,omitempty"`
	ToolChoice       *claudeToolChoice     `json:"tool_choice,omitempty"`
	Tools            []claudeTool          `json:"tools,omitempty"`
	ServiceTier      string                `json:"service_tier,omitempty"`
	Thinking         *claudeThinkingConfig `json:"thinking,omitempty"`
	AnthropicVersion string                `json:"anthropic_version,omitempty"`
}

type claudeTextGenResponse struct {
	Id           string                 `json:"id"`
	Type         string                 `json:"type"`
	Role         string                 `json:"role"`
	Content      []claudeTextGenContent `json:"content"`
	Model        string                 `json:"model"`
	StopReason   *string                `json:"stop_reason"`
	StopSequence *string                `json:"stop_sequence"`
	Usage        claudeTextGenUsage     `json:"usage"`
	Error        *claudeTextGenError    `json:"error"`
}

type claudeTextGenContent struct {
	Type      string                 `json:"type,omitempty"`
	Text      string                 `json:"text,omitempty"`
	Id        string                 `json:"id,omitempty"`        // For tool_use
	Name      string                 `json:"name,omitempty"`      // For tool_use
	Input     map[string]interface{} `json:"input,omitempty"`     // For tool_use
	Signature string                 `json:"signature,omitempty"` // For thinking
	Thinking  string                 `json:"thinking,omitempty"`  // For thinking
}

type claudeTextGenUsage struct {
	InputTokens              int    `json:"input_tokens,omitempty"`
	OutputTokens             int    `json:"output_tokens,omitempty"`
	CacheReadInputTokens     int    `json:"cache_read_input_tokens,omitempty"`
	CacheCreationInputTokens int    `json:"cache_creation_input_tokens,omitempty"`
	ServiceTier              string `json:"service_tier,omitempty"`
}

type claudeTextGenError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

type claudeTextGenStreamResponse struct {
	Type         string                 `json:"type"`
	Message      *claudeTextGenResponse `json:"message,omitempty"`
	Index        *int                   `json:"index,omitempty"`
	ContentBlock *claudeTextGenContent  `json:"content_block,omitempty"`
	Delta        *claudeTextGenDelta    `json:"delta,omitempty"`
	Usage        *claudeTextGenUsage    `json:"usage,omitempty"`
}

type claudeTextGenDelta struct {
	Type         string  `json:"type"`
	Text         string  `json:"text,omitempty"`
	PartialJson  string  `json:"partial_json,omitempty"`
	StopReason   *string `json:"stop_reason,omitempty"`
	StopSequence *string `json:"stop_sequence,omitempty"`
}

func (c *claudeProviderInitializer) ValidateConfig(config *ProviderConfig) error {
	if len(config.apiTokens) == 0 {
		return errors.New("no apiToken found in provider config")
	}
	return nil
}

func (c *claudeProviderInitializer) DefaultCapabilities() map[string]string {
	return map[string]string{
		string(ApiNameChatCompletion):    PathAnthropicMessages,
		string(ApiNameCompletion):        PathAnthropicComplete,
		string(ApiNameAnthropicMessages): PathAnthropicMessages,
		// docs: https://docs.anthropic.com/en/docs/build-with-claude/embeddings#voyage-http-api
		string(ApiNameEmbeddings): PathOpenAIEmbeddings,
		string(ApiNameModels):     PathOpenAIModels,
	}
}

func (c *claudeProviderInitializer) CreateProvider(config ProviderConfig) (Provider, error) {
	config.setDefaultCapabilities(c.DefaultCapabilities())
	return &claudeProvider{
		config:       config,
		contextCache: createContextCache(&config),
	}, nil
}

type claudeProvider struct {
	config       ProviderConfig
	contextCache *contextCache
}

type claudeStream struct {
	finishReason *string
	pending      string
	tools        map[int]*claudeStreamTool
	messageId    string
	usage        usage
	serviceTier  string
}

type claudeStreamTool struct {
	index    int
	initial  string
	hasDelta bool
}

func (c *claudeProvider) GetProviderType() string {
	return providerTypeClaude
}

func (c *claudeProvider) OnRequestHeaders(ctx wrapper.HttpContext, apiName ApiName) error {
	c.config.handleRequestHeaders(c, ctx, apiName)
	return nil
}

func (c *claudeProvider) TransformRequestHeaders(ctx wrapper.HttpContext, apiName ApiName, headers http.Header) {
	util.OverwriteRequestPathHeaderByCapability(headers, string(apiName), c.config.capabilities)
	util.OverwriteRequestHostHeader(headers, claudeDomain)

	headers.Set("x-api-key", c.config.GetApiTokenInUse(ctx))

	if c.config.apiVersion == "" {
		c.config.apiVersion = claudeDefaultVersion
	}

	headers.Set("anthropic-version", c.config.apiVersion)
}

func (c *claudeProvider) OnRequestBody(ctx wrapper.HttpContext, apiName ApiName, body []byte) (types.Action, error) {
	if !c.config.isSupportedAPI(apiName) {
		return types.ActionContinue, nil
	}
	return c.config.handleRequestBody(c, c.contextCache, ctx, apiName, body)
}

func (c *claudeProvider) TransformRequestBody(ctx wrapper.HttpContext, apiName ApiName, body []byte) ([]byte, error) {
	if apiName != ApiNameChatCompletion {
		return c.config.defaultTransformRequestBody(ctx, apiName, body)
	}
	request := &chatCompletionRequest{}
	if err := c.config.parseRequestAndMapModel(ctx, request, body); err != nil {
		return nil, err
	}
	claudeRequest, err := c.buildClaudeTextGenRequest(request)
	if err != nil {
		return nil, err
	}
	return json.Marshal(claudeRequest)
}

func (c *claudeProvider) TransformResponseBody(ctx wrapper.HttpContext, apiName ApiName, body []byte) ([]byte, error) {
	if apiName != ApiNameChatCompletion {
		return body, nil
	}
	claudeResponse := &claudeTextGenResponse{}
	if err := json.Unmarshal(body, claudeResponse); err != nil {
		return nil, fmt.Errorf("unable to unmarshal claude response: %v", err)
	}
	if claudeResponse.Error != nil {
		return nil, fmt.Errorf("claude response error, error_type: %s, error_message: %s", claudeResponse.Error.Type, claudeResponse.Error.Message)
	}
	response := c.responseClaude2OpenAI(ctx, claudeResponse)
	return json.Marshal(response)
}

func (c *claudeProvider) OnStreamingResponseBody(ctx wrapper.HttpContext, name ApiName, chunk []byte, isLastChunk bool) ([]byte, error) {
	if name != ApiNameChatCompletion {
		return chunk, nil
	}
	const key = "claudeResponseStream"
	state, _ := ctx.GetContext(key).(*claudeStream)
	if state == nil {
		state = &claudeStream{tools: make(map[int]*claudeStreamTool)}
		ctx.SetContext(key, state)
	}
	var out strings.Builder
	data := state.pending + string(chunk)
	state.pending = ""
	for len(data) > 0 {
		line, rest, complete := strings.Cut(data, "\n")
		if !complete && !isLastChunk {
			state.pending = line
			break
		}
		data = rest
		raw, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		var event claudeTextGenStreamResponse
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			log.Errorf("invalid Claude stream event: %v", err)
			continue
		}
		if response := state.convert(ctx, &event); response != nil {
			body, err := json.Marshal(response)
			if err != nil {
				return nil, err
			}
			c.appendResponse(&out, string(body))
			if event.Type == "message_stop" {
				response.Choices = []chatCompletionChoice{}
				response.Usage = &state.usage
				usageBody, err := json.Marshal(response)
				if err != nil {
					return nil, err
				}
				c.appendResponse(&out, string(usageBody))
				c.appendResponse(&out, "[DONE]")
			}
		}
	}
	return []byte(out.String()), nil
}

func (c *claudeProvider) buildClaudeTextGenRequest(origRequest *chatCompletionRequest) (*claudeTextGenRequest, error) {
	claudeRequest := claudeTextGenRequest{
		Model:         origRequest.Model,
		MaxTokens:     origRequest.getMaxTokens(),
		StopSequences: origRequest.Stop,
		Stream:        origRequest.Stream,
		Temperature:   origRequest.Temperature,
		TopP:          origRequest.TopP,
		// ServiceTier:   origRequest.ServiceTier,
	}
	if claudeRequest.MaxTokens == 0 {
		claudeRequest.MaxTokens = claudeDefaultMaxTokens
	}

	for _, message := range origRequest.Messages {
		if message.Role == roleSystem {
			claudeRequest.System = &claudeSystemPrompt{
				StringValue: message.StringContent(),
				IsArray:     false,
			}
			continue
		}

		claudeMessage := claudeChatMessage{
			Role: message.Role,
		}
		if message.IsStringContent() && len(message.ToolCalls) == 0 {
			claudeMessage.Content = NewStringContent(message.StringContent())
		} else {
			chatMessageContents := make([]claudeChatMessageContent, 0)
			for _, messageContent := range message.ParseContent() {
				switch messageContent.Type {
				case contentTypeText:
					if messageContent.Text == "" && len(message.ToolCalls) > 0 {
						continue
					}
					chatMessageContents = append(chatMessageContents, claudeChatMessageContent{
						Type: contentTypeText,
						Text: messageContent.Text,
					})
				case contentTypeImageUrl:
					if strings.HasPrefix(messageContent.ImageUrl.Url, "data:") {
						parts := strings.SplitN(messageContent.ImageUrl.Url, ";", 2)
						if len(parts) != 2 {
							log.Errorf("invalid image url format: %s", messageContent.ImageUrl.Url)
							continue
						}
						chatMessageContents = append(chatMessageContents, claudeChatMessageContent{
							Type: "image",
							Source: &claudeChatMessageContentSource{
								Type:      "base64",
								MediaType: strings.TrimPrefix(parts[0], "data:"),
								Data:      strings.TrimPrefix(parts[1], "base64,"),
							},
						})
					} else {
						chatMessageContents = append(chatMessageContents, claudeChatMessageContent{
							Type: "image",
							Source: &claudeChatMessageContentSource{
								Type: "url",
								Url:  messageContent.ImageUrl.Url,
							},
						})
					}
				case contentTypeFile:
					chatMessageContents = append(chatMessageContents, claudeChatMessageContent{
						Type: "file",
						Source: &claudeChatMessageContentSource{
							Type:   "url",
							FileId: messageContent.File.FileId,
						},
					})
				default:
					log.Errorf("Unsupported content type: %s", messageContent.Type)
					continue
				}
			}
			for _, call := range message.ToolCalls {
				input := map[string]interface{}{}
				if call.Function.Arguments != "" {
					dec := json.NewDecoder(strings.NewReader(call.Function.Arguments))
					dec.UseNumber()
					if !json.Valid([]byte(call.Function.Arguments)) || dec.Decode(&input) != nil || input == nil {
						return nil, errors.New("invalid Claude tool arguments")
					}
				}
				chatMessageContents = append(chatMessageContents, claudeChatMessageContent{Type: "tool_use", Id: call.Id, Name: call.Function.Name, Input: input})
			}
			claudeMessage.Content = NewArrayContent(chatMessageContents)
		}
		if message.Role == roleTool {
			result := claudeChatMessageContent{Type: "tool_result", ToolUseId: message.ToolCallId, Content: claudeMessage.Content}
			if n := len(claudeRequest.Messages); n > 0 {
				prev := &claudeRequest.Messages[n-1]
				if prev.Role == roleUser && len(prev.Content.ArrayValue) > 0 && prev.Content.ArrayValue[0].Type == "tool_result" {
					prev.Content.ArrayValue = append(prev.Content.ArrayValue, result)
					continue
				}
			}
			claudeMessage.Role = roleUser
			claudeMessage.Content = NewArrayContent([]claudeChatMessageContent{result})
		}
		claudeRequest.Messages = append(claudeRequest.Messages, claudeMessage)
	}

	for _, tool := range origRequest.Tools {
		claudeTool := claudeTool{
			Name:        tool.Function.Name,
			Description: tool.Function.Description,
			InputSchema: tool.Function.Parameters,
		}
		claudeRequest.Tools = append(claudeRequest.Tools, claudeTool)
	}

	if tc := origRequest.getToolChoiceObject(); tc != nil {
		claudeRequest.ToolChoice = &claudeToolChoice{
			Name:                   tc.Function.Name,
			Type:                   "tool",
			DisableParallelToolUse: !origRequest.ParallelToolCalls,
		}
	}

	return &claudeRequest, nil
}

func (c *claudeProvider) responseClaude2OpenAI(ctx wrapper.HttpContext, origResponse *claudeTextGenResponse) *chatCompletionResponse {
	msg := &chatMessage{Role: roleAssistant}
	var text strings.Builder
	for _, block := range origResponse.Content {
		switch block.Type {
		case "text", "":
			text.WriteString(block.Text)
		case "tool_use":
			msg.ToolCalls = append(msg.ToolCalls, toolCall{Index: len(msg.ToolCalls), Id: block.Id, Type: "function", Function: functionCall{Name: block.Name, Arguments: block.arguments()}})
		}
	}
	if text.Len() > 0 {
		msg.Content = text.String()
	}
	choice := chatCompletionChoice{Index: 0, Message: msg,
		FinishReason: util.Ptr(stopReasonClaude2OpenAI(origResponse.StopReason)),
	}

	response := &chatCompletionResponse{
		Id:                origResponse.Id,
		Created:           time.Now().UnixMilli() / 1000,
		Model:             ctx.GetStringContext(ctxKeyFinalRequestModel, ""),
		SystemFingerprint: "",
		Object:            objectChatCompletion,
		Choices:           []chatCompletionChoice{choice},
	}

	// Include usage information if available
	if origResponse.Usage.InputTokens > 0 || origResponse.Usage.OutputTokens > 0 {
		response.Usage = &usage{
			PromptTokens:     origResponse.Usage.InputTokens,
			CompletionTokens: origResponse.Usage.OutputTokens,
			TotalTokens:      origResponse.Usage.InputTokens + origResponse.Usage.OutputTokens,
		}
	}

	return response
}

func stopReasonClaude2OpenAI(reason *string) string {
	if reason == nil {
		return ""
	}
	switch *reason {
	case "tool_use":
		return finishReasonToolCall
	case "end_turn":
		return finishReasonStop
	case "stop_sequence":
		return finishReasonStop
	case "max_tokens":
		return finishReasonLength
	default:
		return *reason
	}
}

func (block *claudeTextGenContent) arguments() string {
	if len(block.Input) == 0 {
		return "{}"
	}
	data, _ := json.Marshal(block.Input)
	return string(data)
}

func (s *claudeStream) convert(ctx wrapper.HttpContext, event *claudeTextGenStreamResponse) *chatCompletionResponse {
	choice := chatCompletionChoice{Delta: &chatMessage{}}
	index := 0
	if event.Index != nil {
		index = *event.Index
	}
	switch event.Type {
	case "message_start":
		if event.Message == nil {
			return nil
		}
		s.messageId = event.Message.Id
		s.usage.PromptTokens = event.Message.Usage.InputTokens
		s.usage.CompletionTokens = event.Message.Usage.OutputTokens
		s.serviceTier = event.Message.Usage.ServiceTier
		choice.Delta.Role = roleAssistant
		choice.Delta.Content = ""
	case "content_block_start":
		block := event.ContentBlock
		if block == nil || block.Type != "tool_use" {
			return nil
		}
		tool := &claudeStreamTool{index: len(s.tools), initial: block.arguments()}
		s.tools[index] = tool
		choice.Delta.ToolCalls = []toolCall{{Index: tool.index, Id: block.Id, Type: "function", Function: functionCall{Name: block.Name}}}
	case "content_block_delta":
		if event.Delta == nil {
			return nil
		}
		if event.Delta.Type == "input_json_delta" {
			tool := s.tools[index]
			if tool == nil || event.Delta.PartialJson == "" {
				return nil
			}
			tool.hasDelta = true
			choice.Delta.ToolCalls = []toolCall{{Index: tool.index, Type: "function", Function: functionCall{Arguments: event.Delta.PartialJson}}}
		} else {
			choice.Delta.Content = event.Delta.Text
		}
	case "content_block_stop":
		tool := s.tools[index]
		if tool == nil || tool.hasDelta {
			return nil
		}
		choice.Delta.ToolCalls = []toolCall{{Index: tool.index, Type: "function", Function: functionCall{Arguments: tool.initial}}}
	case "message_delta":
		if event.Delta == nil {
			return nil
		}
		if event.Usage != nil {
			s.usage.CompletionTokens = event.Usage.OutputTokens
		}
		// A finish reason can complete the Responses stream on EOF. Wait for Claude's terminal event.
		if event.Delta.StopReason != nil {
			s.finishReason = util.Ptr(stopReasonClaude2OpenAI(event.Delta.StopReason))
		}
		return nil
	case "message_stop":
		choice.FinishReason = s.finishReason
		s.usage.TotalTokens = s.usage.PromptTokens + s.usage.CompletionTokens
	default:
		return nil
	}
	response := &chatCompletionResponse{Id: s.messageId, Created: time.Now().Unix(), Model: ctx.GetStringContext(ctxKeyFinalRequestModel, ""), Object: objectChatCompletionChunk, Choices: []chatCompletionChoice{choice}, ServiceTier: s.serviceTier}
	return response
}

func (c *claudeProvider) appendResponse(responseBuilder *strings.Builder, responseBody string) {
	responseBuilder.WriteString(fmt.Sprintf("%s %s\n\n", streamDataItemKey, responseBody))
}

func (c *claudeProvider) insertHttpContextMessage(body []byte, content string, onlyOneSystemBeforeFile bool) ([]byte, error) {
	request := &claudeTextGenRequest{}
	if err := json.Unmarshal(body, request); err != nil {
		return nil, fmt.Errorf("unable to unmarshal request: %v", err)
	}

	systemStr := request.System.String()
	if systemStr == "" {
		request.System = &claudeSystemPrompt{
			StringValue: content,
			IsArray:     false,
		}
	} else {
		request.System = &claudeSystemPrompt{
			StringValue: content + "\n" + systemStr,
			IsArray:     false,
		}
	}

	return json.Marshal(request)
}

func (c *claudeProvider) GetApiName(path string) ApiName {
	if strings.Contains(path, PathAnthropicMessages) {
		return ApiNameChatCompletion
	}
	if strings.Contains(path, PathAnthropicComplete) {
		return ApiNameCompletion
	}
	if strings.Contains(path, PathOpenAIModels) {
		return ApiNameModels
	}
	if strings.Contains(path, PathOpenAIEmbeddings) {
		return ApiNameEmbeddings
	}
	return ""
}
