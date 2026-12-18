package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/SchemaBio/Octopus/pkg/ai/ssrf"
)

const defaultAnthropicVersion = "2023-06-01"

// ProviderConfig defines connection and protocol parameters for a model provider.
type ProviderConfig struct {
	BaseURL          string   `json:"base_url"`
	APIKey           string   `json:"api_key"`
	Model            string   `json:"model"`
	AllowPrivate     bool     `json:"allow_private,omitempty"`
	Protocol         Protocol `json:"protocol"`
	AnthropicVersion string   `json:"anthropic_version,omitempty"`
}

// ProviderClient implements Provider over OpenAI Responses, OpenAI Chat Completions
// (including DeepSeek compatibility), and Anthropic Messages APIs with SSRF guards
// and strict schema enforcement.
type ProviderClient struct {
	cfg  ProviderConfig
	http *http.Client
	mu   sync.Mutex
	caps ModelCapabilities
}

// NewProviderClient validates cfg against SSRF rules and constructs a ProviderClient.
func NewProviderClient(cfg ProviderConfig) (*ProviderClient, error) {
	if cfg.Protocol == "" {
		cfg.Protocol = ProtocolOpenAIResponses
	}
	if cfg.BaseURL == "" {
		switch cfg.Protocol {
		case ProtocolAnthropic:
			cfg.BaseURL = "https://api.anthropic.com/v1"
		default:
			cfg.BaseURL = "https://api.openai.com/v1"
		}
	}
	if _, err := ssrf.ValidateEndpoint(cfg.BaseURL, cfg.AllowPrivate); err != nil {
		return nil, err
	}
	switch cfg.Protocol {
	case ProtocolOpenAIResponses, ProtocolOpenAIChat, ProtocolAnthropic:
	default:
		return nil, errors.New("unsupported model protocol")
	}
	if cfg.AnthropicVersion == "" {
		cfg.AnthropicVersion = defaultAnthropicVersion
	}
	return &ProviderClient{
		cfg:  cfg,
		http: ssrf.NewModelHTTPClient(cfg.AllowPrivate),
	}, nil
}

// SetHTTPClient overrides the underlying HTTP client (primarily for testing).
func (c *ProviderClient) SetHTTPClient(client *http.Client) {
	if client != nil {
		c.http = client
	}
}

// Config returns a copy of the provider configuration with APIKey scrubbed.
func (c *ProviderClient) PublicConfig() ProviderConfig {
	cp := c.cfg
	cp.APIKey = ""
	return cp
}

// Capabilities returns the capabilities observed on this provider client.
func (c *ProviderClient) Capabilities(context.Context) (ModelCapabilities, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.caps, nil
}

func (c *ProviderClient) request(ctx context.Context, r GenerateRequest, stream bool) (*http.Response, error) {
	if c.cfg.APIKey == "" {
		return nil, ErrEmptyAPIKey
	}
	model := r.Model
	if model == "" {
		model = c.cfg.Model
	}
	if model == "" {
		return nil, errors.New("model is required")
	}
	if c.cfg.Protocol == ProtocolAnthropic {
		return c.requestAnthropic(ctx, r, model, stream)
	}
	return c.requestOpenAI(ctx, r, model, stream)
}

func (c *ProviderClient) requestOpenAI(ctx context.Context, r GenerateRequest, model string, stream bool) (*http.Response, error) {
	endpoint, _ := url.Parse(c.cfg.BaseURL)
	deepseekChat := endpoint != nil && strings.EqualFold(endpoint.Hostname(), "api.deepseek.com") && c.cfg.Protocol == ProtocolOpenAIChat
	schemaName := strings.TrimSpace(r.SchemaName)
	if schemaName == "" {
		schemaName = "octopus_output"
	}
	system := r.System
	if deepseekChat && r.JSONSchema != nil {
		schema, err := json.Marshal(r.JSONSchema)
		if err != nil {
			return nil, errors.New("invalid model schema")
		}
		system += "\nReturn only a JSON object conforming to this JSON Schema: " + string(schema)
	}
	p := map[string]any{"model": model, "stream": stream}
	path := "responses"
	if c.cfg.Protocol == ProtocolOpenAIResponses {
		p["input"] = r.Prompt
		p["instructions"] = r.System
		p["store"] = false
		if r.JSONSchema != nil {
			p["text"] = map[string]any{"format": map[string]any{"type": "json_schema", "name": schemaName, "strict": true, "schema": r.JSONSchema}}
		}
		if r.MaxTokens != nil {
			p["max_output_tokens"] = *r.MaxTokens
		}
	} else {
		path = "chat/completions"
		p["messages"] = []map[string]string{{"role": "system", "content": system}, {"role": "user", "content": r.Prompt}}
		if r.JSONSchema != nil {
			p["response_format"] = map[string]any{"type": "json_schema", "json_schema": map[string]any{"name": schemaName, "strict": true, "schema": r.JSONSchema}}
			if deepseekChat {
				p["response_format"] = map[string]any{"type": "json_object"}
			}
		}
		if r.MaxTokens != nil {
			p["max_completion_tokens"] = *r.MaxTokens
			if deepseekChat {
				delete(p, "max_completion_tokens")
				p["max_tokens"] = *r.MaxTokens
			}
		}
		if stream {
			p["stream_options"] = map[string]bool{"include_usage": true}
		}
	}
	if r.Temperature != nil {
		p["temperature"] = *r.Temperature
	}
	if len(r.Tools) > 0 || len(r.History) > 0 {
		if stream {
			return nil, errors.New("streaming tool execution is not supported")
		}
		tools := []any{}
		for _, t := range r.Tools {
			f := map[string]any{"name": t.Name, "description": t.Description, "parameters": t.Parameters, "strict": true}
			if deepseekChat && !strings.HasPrefix(endpoint.Path, "/beta") {
				delete(f, "strict")
			}
			if c.cfg.Protocol == ProtocolOpenAIResponses {
				f["type"] = "function"
				tools = append(tools, f)
			} else {
				tools = append(tools, map[string]any{"type": "function", "function": f})
			}
		}
		if len(tools) > 0 {
			p["tools"] = tools
			p["parallel_tool_calls"] = false
		}
		if c.cfg.Protocol == ProtocolOpenAIResponses {
			input := []any{map[string]any{"role": "user", "content": r.Prompt}}
			for _, turn := range r.History {
				if len(turn.ResponseItems) > 0 {
					for _, item := range turn.ResponseItems {
						input = append(input, item)
					}
				} else {
					for _, call := range turn.Calls {
						input = append(input, map[string]any{"type": "function_call", "call_id": call.ID, "name": call.Name, "arguments": call.Arguments})
					}
				}
				for _, out := range turn.Outputs {
					input = append(input, map[string]any{"type": "function_call_output", "call_id": out.CallID, "output": out.Output})
				}
			}
			p["input"] = input
		} else {
			messages := []any{map[string]any{"role": "system", "content": system}, map[string]any{"role": "user", "content": r.Prompt}}
			for _, turn := range r.History {
				calls := []any{}
				for _, call := range turn.Calls {
					calls = append(calls, map[string]any{"id": call.ID, "type": "function", "function": map[string]any{"name": call.Name, "arguments": call.Arguments}})
				}
				message := map[string]any{"role": "assistant", "tool_calls": calls}
				if deepseekChat && turn.ReasoningContent != "" {
					message["reasoning_content"] = turn.ReasoningContent
				}
				messages = append(messages, message)
				for _, out := range turn.Outputs {
					messages = append(messages, map[string]any{"role": "tool", "tool_call_id": out.CallID, "content": out.Output})
				}
			}
			p["messages"] = messages
		}
	}
	b, err := json.Marshal(p)
	if err != nil {
		return nil, errors.New("invalid model request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.cfg.BaseURL, "/")+"/"+path, bytes.NewReader(b))
	if err != nil {
		return nil, errors.New("invalid model endpoint")
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	req.Header.Set("Content-Type", "application/json")
	return c.doRequest(req)
}

func (c *ProviderClient) requestAnthropic(ctx context.Context, r GenerateRequest, model string, stream bool) (*http.Response, error) {
	if (len(r.Tools) > 0 || len(r.History) > 0) && stream {
		return nil, errors.New("streaming tool execution is not supported")
	}
	maxTokens := 4096
	if r.MaxTokens != nil && *r.MaxTokens > 0 {
		maxTokens = *r.MaxTokens
	}
	system := r.System
	if r.JSONSchema != nil {
		schema, err := json.Marshal(r.JSONSchema)
		if err != nil {
			return nil, errors.New("invalid model schema")
		}
		system += "\nReturn only a JSON value conforming strictly to this JSON Schema: " + string(schema)
	}
	messages := []any{
		map[string]any{"role": "user", "content": r.Prompt},
	}
	for _, turn := range r.History {
		assistantBlocks := make([]any, 0, len(turn.Calls))
		for _, call := range turn.Calls {
			var inputObj any = map[string]any{}
			if strings.TrimSpace(call.Arguments) != "" {
				_ = json.Unmarshal([]byte(call.Arguments), &inputObj)
			}
			assistantBlocks = append(assistantBlocks, map[string]any{
				"type":  "tool_use",
				"id":    call.ID,
				"name":  call.Name,
				"input": inputObj,
			})
		}
		if len(assistantBlocks) > 0 {
			messages = append(messages, map[string]any{"role": "assistant", "content": assistantBlocks})
		}
		userBlocks := make([]any, 0, len(turn.Outputs))
		for _, out := range turn.Outputs {
			userBlocks = append(userBlocks, map[string]any{
				"type":        "tool_result",
				"tool_use_id": out.CallID,
				"content":     out.Output,
			})
		}
		if len(userBlocks) > 0 {
			messages = append(messages, map[string]any{"role": "user", "content": userBlocks})
		}
	}
	p := map[string]any{
		"model":      model,
		"max_tokens": maxTokens,
		"messages":   messages,
		"stream":     stream,
	}
	if strings.TrimSpace(system) != "" {
		p["system"] = system
	}
	if r.Temperature != nil {
		p["temperature"] = *r.Temperature
	}
	if len(r.Tools) > 0 {
		tools := make([]any, 0, len(r.Tools))
		for _, t := range r.Tools {
			schema := t.Parameters
			if schema == nil {
				schema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			tools = append(tools, map[string]any{
				"name":         t.Name,
				"description":  t.Description,
				"input_schema": schema,
			})
		}
		p["tools"] = tools
	}
	b, err := json.Marshal(p)
	if err != nil {
		return nil, errors.New("invalid model request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.cfg.BaseURL, "/")+"/messages", bytes.NewReader(b))
	if err != nil {
		return nil, errors.New("invalid model endpoint")
	}
	req.Header.Set("x-api-key", c.cfg.APIKey)
	req.Header.Set("anthropic-version", c.cfg.AnthropicVersion)
	req.Header.Set("Content-Type", "application/json")
	return c.doRequest(req)
}

func (c *ProviderClient) doRequest(req *http.Request) (*http.Response, error) {
	res, err := c.http.Do(req)
	if err != nil {
		if modelRequestTimedOut(err) {
			return nil, ErrRequestTimeout
		}
		return nil, errors.New("model transport unavailable")
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		res.Body.Close()
		if res.StatusCode == http.StatusRequestTimeout || res.StatusCode == http.StatusGatewayTimeout {
			return nil, ErrRequestTimeout
		}
		return nil, fmt.Errorf("model request failed (HTTP %d)", res.StatusCode)
	}
	return res, nil
}

func modelRequestTimedOut(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

type openaiWire struct {
	Status            string `json:"status"`
	IncompleteDetails struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
	Output []struct {
		Type      string `json:"type"`
		CallID    string `json:"call_id"`
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
		Content   []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"output"`
	Choices []struct {
		Message struct {
			ReasoningContent string `json:"reasoning_content"`
			Content          string `json:"content"`
			ToolCalls        []struct {
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"message"`
		Finish string `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		Input      int `json:"input_tokens"`
		Output     int `json:"output_tokens"`
		Prompt     int `json:"prompt_tokens"`
		Completion int `json:"completion_tokens"`
	} `json:"usage"`
}

type anthropicWire struct {
	StopReason string `json:"stop_reason"`
	Content    []struct {
		Type  string          `json:"type"`
		Text  string          `json:"text"`
		ID    string          `json:"id"`
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	} `json:"content"`
	Usage struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

// Generate runs a non-streaming model request and enforces optional JSON Schema validation.
func (c *ProviderClient) Generate(ctx context.Context, r GenerateRequest) (GenerateResult, error) {
	res, err := c.request(ctx, r, false)
	if err != nil {
		return GenerateResult{}, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		if modelRequestTimedOut(err) {
			return GenerateResult{}, ErrRequestTimeout
		}
		return GenerateResult{}, errors.New("model response unreadable")
	}

	if c.cfg.Protocol == ProtocolAnthropic {
		return c.parseAnthropicGenerate(b, r)
	}
	return c.parseOpenAIGenerate(b, r)
}

func (c *ProviderClient) parseOpenAIGenerate(b []byte, r GenerateRequest) (GenerateResult, error) {
	var w openaiWire
	if json.Unmarshal(b, &w) != nil {
		return GenerateResult{}, errors.New("model response malformed")
	}
	out := GenerateResult{FinishReason: w.Status, InputTokens: w.Usage.Input, OutputTokens: w.Usage.Output}
	if c.cfg.Protocol == ProtocolOpenAIChat {
		if len(w.Choices) == 0 {
			return out, errors.New("model returned no choices")
		}
		out.Content = w.Choices[0].Message.Content
		out.ReasoningContent = w.Choices[0].Message.ReasoningContent
		out.FinishReason = w.Choices[0].Finish
		out.InputTokens = w.Usage.Prompt
		out.OutputTokens = w.Usage.Completion
		for _, call := range w.Choices[0].Message.ToolCalls {
			if call.Type != "function" {
				return out, errors.New("unsupported tool call type")
			}
			out.ToolCalls = append(out.ToolCalls, ToolCall{ID: call.ID, Name: call.Function.Name, Arguments: call.Function.Arguments})
		}
	} else {
		for _, o := range w.Output {
			if o.Type == "function_call" {
				out.ToolCalls = append(out.ToolCalls, ToolCall{ID: o.CallID, Name: o.Name, Arguments: o.Arguments})
			}
			for _, v := range o.Content {
				if v.Type == "output_text" {
					out.Content += v.Text
				}
			}
		}
		var raw struct {
			Output []json.RawMessage `json:"output"`
		}
		if json.Unmarshal(b, &raw) == nil {
			out.ResponseItems = raw.Output
		}
	}
	if (c.cfg.Protocol == ProtocolOpenAIChat && out.FinishReason == "length") ||
		(c.cfg.Protocol == ProtocolOpenAIResponses && w.Status == "incomplete" && w.IncompleteDetails.Reason == "max_output_tokens") {
		return out, ErrOutputLimit
	}
	if len(out.ToolCalls) > 0 {
		if len(r.Tools) == 0 || len(out.ToolCalls) > 100 {
			return out, errors.New("unexpected tool calls")
		}
		if (c.cfg.Protocol == ProtocolOpenAIResponses && w.Status != "completed") ||
			(c.cfg.Protocol == ProtocolOpenAIChat && out.FinishReason != "tool_calls") {
			return out, errors.New("incomplete tool call output")
		}
		if err := validateToolCalls(out.ToolCalls); err != nil {
			return out, err
		}
		c.recordCaps(b, r, true)
		return out, nil
	}
	if out.Content == "" ||
		(c.cfg.Protocol == ProtocolOpenAIChat && out.FinishReason != "stop") ||
		(c.cfg.Protocol == ProtocolOpenAIResponses && out.FinishReason != "completed") {
		return out, errors.New("model output incomplete")
	}
	if r.JSONSchema != nil {
		candidate := UnwrapJSONFence(out.Content)
		if err := ValidateJSON(candidate, r.JSONSchema); err != nil {
			return out, fmt.Errorf("%w: %w", ErrInvalidOutput, err)
		}
		out.Content = candidate
	}
	c.recordCaps(b, r, false)
	return out, nil
}

func (c *ProviderClient) parseAnthropicGenerate(b []byte, r GenerateRequest) (GenerateResult, error) {
	var w anthropicWire
	if json.Unmarshal(b, &w) != nil {
		return GenerateResult{}, errors.New("model response malformed")
	}
	out := GenerateResult{
		InputTokens:  w.Usage.InputTokens,
		OutputTokens: w.Usage.OutputTokens,
	}
	switch w.StopReason {
	case "end_turn", "stop_sequence":
		out.FinishReason = "stop"
	case "tool_use":
		out.FinishReason = "tool_calls"
	case "max_tokens":
		out.FinishReason = "length"
	default:
		out.FinishReason = w.StopReason
	}
	for _, block := range w.Content {
		switch block.Type {
		case "text":
			out.Content += block.Text
		case "tool_use":
			args := strings.TrimSpace(string(block.Input))
			if args == "" {
				args = "{}"
			}
			out.ToolCalls = append(out.ToolCalls, ToolCall{
				ID:        block.ID,
				Name:      block.Name,
				Arguments: args,
			})
		}
	}
	if out.FinishReason == "length" {
		return out, ErrOutputLimit
	}
	if len(out.ToolCalls) > 0 {
		if len(r.Tools) == 0 || len(out.ToolCalls) > 100 {
			return out, errors.New("unexpected tool calls")
		}
		if out.FinishReason != "tool_calls" {
			return out, errors.New("incomplete tool call output")
		}
		if err := validateToolCalls(out.ToolCalls); err != nil {
			return out, err
		}
		c.recordCaps(b, r, true)
		return out, nil
	}
	if out.Content == "" || out.FinishReason != "stop" {
		return out, errors.New("model output incomplete")
	}
	if r.JSONSchema != nil {
		candidate := UnwrapJSONFence(out.Content)
		if err := ValidateJSON(candidate, r.JSONSchema); err != nil {
			return out, fmt.Errorf("%w: %w", ErrInvalidOutput, err)
		}
		out.Content = candidate
	}
	c.recordCaps(b, r, false)
	return out, nil
}

func validateToolCalls(calls []ToolCall) error {
	seen := map[string]bool{}
	for _, call := range calls {
		if call.ID == "" || seen[call.ID] || !json.Valid([]byte(call.Arguments)) {
			return errors.New("invalid tool call")
		}
		seen[call.ID] = true
	}
	return nil
}

func (c *ProviderClient) recordCaps(raw []byte, r GenerateRequest, usedTools bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var metadata map[string]json.RawMessage
	_ = json.Unmarshal(raw, &metadata)
	if len(metadata["usage"]) > 0 && string(metadata["usage"]) != "null" {
		c.caps.UsageReporting = true
	}
	if r.JSONSchema != nil {
		c.caps.StructuredOutput = true
	}
	if usedTools {
		c.caps.FunctionCalling = true
	}
}

// Stream initiates an SSE stream and emits incremental token, usage, done, or error events.
func (c *ProviderClient) Stream(ctx context.Context, r GenerateRequest) (<-chan ModelEvent, error) {
	res, err := c.request(ctx, r, true)
	if err != nil {
		return nil, err
	}
	ch := make(chan ModelEvent, 8)
	go func() {
		defer close(ch)
		defer res.Body.Close()
		send := func(e ModelEvent) bool {
			select {
			case ch <- e:
				return true
			case <-ctx.Done():
				return false
			}
		}
		sc := bufio.NewScanner(res.Body)
		sc.Buffer(make([]byte, 4096), 4<<20)
		done := false
		var content strings.Builder
		for sc.Scan() {
			line := sc.Text()
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if data == "[DONE]" {
				done = true
				break
			}
			if c.cfg.Protocol == ProtocolAnthropic {
				var ev struct {
					Type  string `json:"type"`
					Delta struct {
						Type       string `json:"type"`
						Text       string `json:"text"`
						StopReason string `json:"stop_reason"`
					} `json:"delta"`
					Message struct {
						Usage struct {
							InputTokens  int `json:"input_tokens"`
							OutputTokens int `json:"output_tokens"`
						} `json:"usage"`
					} `json:"message"`
					Usage struct {
						OutputTokens int `json:"output_tokens"`
					} `json:"usage"`
				}
				if json.Unmarshal([]byte(data), &ev) != nil {
					send(ModelEvent{Type: "error", Content: "malformed stream"})
					return
				}
				if ev.Type == "error" {
					send(ModelEvent{Type: "error", Content: "model stream failed"})
					return
				}
				if ev.Type == "content_block_delta" && ev.Delta.Text != "" {
					content.WriteString(ev.Delta.Text)
					if !send(ModelEvent{Type: "token", Content: ev.Delta.Text}) {
						return
					}
				}
				if ev.Type == "message_start" && ev.Message.Usage.InputTokens > 0 {
					if !send(ModelEvent{Type: "usage", InputTokens: ev.Message.Usage.InputTokens}) {
						return
					}
				}
				if ev.Type == "message_delta" {
					if ev.Usage.OutputTokens > 0 {
						if !send(ModelEvent{Type: "usage", OutputTokens: ev.Usage.OutputTokens}) {
							return
						}
					}
					if ev.Delta.StopReason != "" && ev.Delta.StopReason != "end_turn" && ev.Delta.StopReason != "stop_sequence" {
						send(ModelEvent{Type: "error", Content: "model output incomplete"})
						return
					}
				}
				if ev.Type == "message_stop" {
					done = true
					break
				}
				continue
			}

			var e struct {
				Type     string     `json:"type"`
				Delta    string     `json:"delta"`
				Response openaiWire `json:"response"`
				Choices  []struct {
					Delta struct {
						Content string `json:"content"`
					} `json:"delta"`
					Finish *string `json:"finish_reason"`
				} `json:"choices"`
				Usage wireUsage `json:"usage"`
			}
			if json.Unmarshal([]byte(data), &e) != nil {
				send(ModelEvent{Type: "error", Content: "malformed stream"})
				return
			}
			if e.Type == "error" || e.Type == "response.failed" || e.Type == "response.incomplete" {
				send(ModelEvent{Type: "error", Content: "model stream failed"})
				return
			}
			delta := e.Delta
			for _, v := range e.Choices {
				delta += v.Delta.Content
				if v.Finish != nil {
					if *v.Finish != "stop" {
						send(ModelEvent{Type: "error", Content: "model output incomplete"})
						return
					}
					done = true
				}
			}
			if delta != "" {
				content.WriteString(delta)
				if !send(ModelEvent{Type: "token", Content: delta}) {
					return
				}
			}
			if e.Type == "response.completed" {
				done = true
				e.Usage = wireUsage{Input: e.Response.Usage.Input, Output: e.Response.Usage.Output}
			}
			if e.Usage.Input+e.Usage.Output+e.Usage.Prompt+e.Usage.Completion > 0 {
				if !send(ModelEvent{Type: "usage", InputTokens: e.Usage.Input + e.Usage.Prompt, OutputTokens: e.Usage.Output + e.Usage.Completion}) {
					return
				}
			}
		}
		if modelRequestTimedOut(sc.Err()) {
			send(ModelEvent{Type: "error", Content: ErrRequestTimeout.Error()})
			return
		}
		if sc.Err() != nil || !done {
			send(ModelEvent{Type: "error", Content: "model stream interrupted"})
			return
		}
		if r.JSONSchema != nil {
			if err := ValidateJSON(UnwrapJSONFence(content.String()), r.JSONSchema); err != nil {
				send(ModelEvent{Type: "error", Content: "model stream violates schema"})
				return
			}
		}
		c.mu.Lock()
		c.caps.Streaming = true
		c.mu.Unlock()
		send(ModelEvent{Type: "done"})
	}()
	return ch, nil
}

type wireUsage struct {
	Input      int `json:"input_tokens"`
	Output     int `json:"output_tokens"`
	Prompt     int `json:"prompt_tokens"`
	Completion int `json:"completion_tokens"`
}

// ProbeCapabilities runs lightweight connectivity, structured-output, and
// streaming checks against a Provider and returns a capability status map.
func ProbeCapabilities(ctx context.Context, p Provider) map[string]string {
	states := map[string]string{
		"connectivity":      "unknown",
		"structured_output": "unknown",
		"streaming":         "unknown",
		"usage_reporting":   "unknown",
		"native_web_search": "unknown",
		"function_calling":  "unknown",
		"search_citations":  "unknown",
	}
	if p == nil {
		return states
	}
	var schema map[string]any
	_ = json.Unmarshal([]byte(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"],"additionalProperties":false}`), &schema)
	if out, err := p.Generate(ctx, GenerateRequest{Prompt: `Return {"ok":true}.`, JSONSchema: schema}); err == nil {
		states["connectivity"] = "supported"
		states["structured_output"] = "supported"
		if out.InputTokens+out.OutputTokens > 0 {
			states["usage_reporting"] = "supported"
		}
	}
	if ch, err := p.Stream(ctx, GenerateRequest{Prompt: "Reply OK."}); err == nil {
		for ev := range ch {
			if ev.Type == "error" {
				break
			}
			if ev.Type == "done" {
				states["streaming"] = "supported"
			}
		}
	}
	return states
}
