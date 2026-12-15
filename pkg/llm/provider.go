package llm

import (
	"context"
	"encoding/json"
	"errors"
)

var (
	// ErrInvalidOutput indicates model output violated strict JSON or JSON Schema constraints.
	ErrInvalidOutput = errors.New("invalid model output")
	// ErrRequestTimeout indicates the model HTTP request or stream timed out.
	ErrRequestTimeout = errors.New("model request timed out")
	// ErrOutputLimit indicates a completed transport with truncated generation (max tokens).
	ErrOutputLimit = errors.New("model output token limit")
	// ErrEmptyAPIKey indicates the provider configuration has no API key.
	ErrEmptyAPIKey = errors.New("api key is empty")
)

// Protocol identifies the upstream wire protocol used to communicate with a model provider.
type Protocol string

const (
	ProtocolOpenAIResponses Protocol = "openai_responses"
	ProtocolOpenAIChat      Protocol = "openai_chat"
	ProtocolAnthropic       Protocol = "anthropic_messages"
)

// SupportedProtocols returns the canonical list of protocols supported by ProviderClient.
func SupportedProtocols() []Protocol {
	return []Protocol{
		ProtocolOpenAIResponses,
		ProtocolOpenAIChat,
		ProtocolAnthropic,
	}
}

// ModelCapabilities reports observed or probed features of a Provider instance.
type ModelCapabilities struct {
	StructuredOutput bool `json:"structured_output"`
	Streaming        bool `json:"streaming"`
	FunctionCalling  bool `json:"function_calling"`
	NativeWebSearch  bool `json:"native_web_search"`
	SearchCitations  bool `json:"search_citations"`
	UsageReporting   bool `json:"usage_reporting"`
}

// GenerateRequest carries prompt, tools, conversation turns, and optional JSON Schema.
type GenerateRequest struct {
	Tools       []Tool            `json:"tools,omitempty"`
	History     []ToolTurn        `json:"history,omitempty"`
	Model       string            `json:"model"`
	Prompt      string            `json:"prompt"`
	System      string            `json:"system,omitempty"`
	SchemaName  string            `json:"schema_name,omitempty"`
	Temperature *float64          `json:"temperature,omitempty"`
	MaxTokens   *int              `json:"max_tokens,omitempty"`
	JSONSchema  map[string]any    `json:"json_schema,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
}

// GenerateResult captures model text, tool calls, token usage, and finish status.
type GenerateResult struct {
	// ReasoningContent stays in memory for multi-turn continuation, outside audit and API output.
	ReasoningContent string            `json:"-"`
	ToolCalls        []ToolCall        `json:"tool_calls,omitempty"`
	ResponseItems    []json.RawMessage `json:"response_items,omitempty"`
	Content          string            `json:"content"`
	InputTokens      int               `json:"input_tokens"`
	OutputTokens     int               `json:"output_tokens"`
	Citations        []string          `json:"citations,omitempty"`
	FinishReason     string            `json:"finish_reason"`
	RawResponse      map[string]any    `json:"raw_response,omitempty"`
}

// Tool declares a read-only or structured function callable by the model.
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// ToolCall represents a single tool invocation requested by the model.
type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ToolOutput returns serialized tool execution results back to the model.
type ToolOutput struct {
	CallID string `json:"call_id"`
	Output string `json:"output"`
}

// ToolTurn pairs an assistant's tool call round with the corresponding tool outputs.
type ToolTurn struct {
	ReasoningContent string            `json:"-"`
	Calls            []ToolCall        `json:"calls"`
	Outputs          []ToolOutput      `json:"outputs"`
	ResponseItems    []json.RawMessage `json:"response_items,omitempty"`
}

// ModelEvent represents one incremental event emitted by Provider.Stream.
type ModelEvent struct {
	InputTokens  int    `json:"input_tokens,omitempty"`
	OutputTokens int    `json:"output_tokens,omitempty"`
	Type         string `json:"type"` // "token", "usage", "citation", "done", "error"
	Content      string `json:"content,omitempty"`
	Error        error  `json:"error,omitempty"`
}

// Provider is the unified model execution contract shared across all Octopus AI modules.
type Provider interface {
	Capabilities(ctx context.Context) (ModelCapabilities, error)
	Generate(ctx context.Context, req GenerateRequest) (GenerateResult, error)
	Stream(ctx context.Context, req GenerateRequest) (<-chan ModelEvent, error)
}
