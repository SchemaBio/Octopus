// Package agent implements a domain-agnostic, bounded, tool-calling LLM agent
// loop with strict JSON decoding, JSON Schema enforcement, domain review
// repair, and sanitized failure diagnostics.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/SchemaBio/Octopus/pkg/ai/strictjson"
	"github.com/SchemaBio/Octopus/pkg/llm"
)

var (
	// ErrOutputInvalid indicates model output or tool output violated contract bounds or schema.
	ErrOutputInvalid = errors.New("agent output invalid")
	// ErrBudgetExceeded indicates tool-call or round limits were exhausted before completion.
	ErrBudgetExceeded = errors.New("agent execution budget exceeded")
	// ErrProvider indicates an upstream model transport or protocol failure.
	ErrProvider = errors.New("model provider failed")
	// ErrUnknownTool indicates the model attempted to invoke a tool not present in the registry.
	ErrUnknownTool = errors.New("unknown tool")
)

// ToolHandler executes a registered tool given validated JSON arguments.
type ToolHandler func(ctx context.Context, args json.RawMessage) (any, error)

// ToolDef pairs a model-visible llm.Tool schema with its Go execution handler.
type ToolDef struct {
	Spec    llm.Tool
	Handler ToolHandler
}

// ToolRegistry manages an explicit allowlist of tools callable during an agent run.
type ToolRegistry struct {
	mu    sync.RWMutex
	order []string
	tools map[string]ToolDef
}

// NewToolRegistry creates an empty ToolRegistry.
func NewToolRegistry() *ToolRegistry {
	return &ToolRegistry{tools: make(map[string]ToolDef)}
}

// Register adds or replaces a tool definition in the registry.
func (r *ToolRegistry) Register(def ToolDef) error {
	name := strings.TrimSpace(def.Spec.Name)
	if name == "" || def.Handler == nil {
		return errors.New("tool name and handler are required")
	}
	def.Spec.Name = name
	if def.Spec.Parameters == nil {
		def.Spec.Parameters = EmptyArgsSchema()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.tools[name]; !exists {
		r.order = append(r.order, name)
	}
	r.tools[name] = def
	return nil
}

// Lookup returns the registered ToolDef for name.
func (r *ToolRegistry) Lookup(name string) (ToolDef, bool) {
	if r == nil {
		return ToolDef{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	def, ok := r.tools[name]
	return def, ok
}

// Specs returns all registered tool specifications in deterministic registration order.
func (r *ToolRegistry) Specs() []llm.Tool {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]llm.Tool, 0, len(r.order))
	for _, name := range r.order {
		out = append(out, r.tools[name].Spec)
	}
	return out
}

// EmptyArgsSchema returns a strict empty-object JSON schema for zero-argument tools.
func EmptyArgsSchema() map[string]any {
	return map[string]any{
		"type":                 "object",
		"properties":           map[string]any{},
		"required":             []any{},
		"additionalProperties": false,
	}
}

// Trace records one tool invocation performed during an agent run.
type Trace struct {
	CallID string          `json:"call_id"`
	Tool   string          `json:"tool"`
	Output json.RawMessage `json:"output,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// RunResult captures the validated raw output, tool traces, token accounting,
// and sanitized diagnostic signals of an agent execution.
type RunResult struct {
	ProviderFailure  string          `json:"provider_failure,omitempty"`
	FinishReason     string          `json:"finish_reason,omitempty"`
	ValidationErrors []string        `json:"output_validation_errors,omitempty"`
	RejectedOutput   string          `json:"rejected_output,omitempty"`
	RejectedOutputs  []string        `json:"rejected_outputs,omitempty"`
	Repairs          int             `json:"output_repairs,omitempty"`
	Raw              json.RawMessage `json:"raw_output,omitempty"`
	Trace            []Trace         `json:"tools,omitempty"`
	InputTokens      int             `json:"input_tokens"`
	OutputTokens     int             `json:"output_tokens"`
	Rounds           int             `json:"rounds"`
	ReviewIssues     []string        `json:"review_issues,omitempty"`
}

// RunOptions configures prompts, schemas, tools, budgets, and domain review hooks.
type RunOptions struct {
	SystemPrompt          string
	SchemaName            string
	Schema                map[string]any
	Tools                 *ToolRegistry
	Model                 string
	Temperature           *float64
	MaxRounds             int
	MaxToolCalls          int
	MaxTokens             int
	ContinuationMaxTokens int
	MaxRepairs            int
	MaxInputBytes         int
	MaxOutputBytes        int
	Timeout               time.Duration
	// Review inspects schema-valid final JSON for domain-specific binding/evidence
	// issues. Returning non-empty issues triggers a bounded repair if budget remains;
	// after budget exhaustion, structurally valid output is returned alongside ReviewIssues.
	Review func(json.RawMessage) []string
}

func (o *RunOptions) normalize() {
	if o.MaxRounds <= 0 {
		o.MaxRounds = 12
	}
	if o.MaxToolCalls <= 0 {
		o.MaxToolCalls = 100
	}
	if o.MaxTokens <= 0 {
		o.MaxTokens = 8192
	}
	if o.ContinuationMaxTokens <= 0 {
		o.ContinuationMaxTokens = 16384
	}
	if o.MaxRepairs < 0 {
		o.MaxRepairs = 0
	} else if o.MaxRepairs == 0 {
		o.MaxRepairs = 1
	}
	if o.MaxInputBytes <= 0 {
		o.MaxInputBytes = 1 << 20
	}
	if o.MaxOutputBytes <= 0 {
		o.MaxOutputBytes = 256 << 10
	}
	if o.Timeout <= 0 {
		o.Timeout = 3 * time.Minute
	}
}

// Run executes a bounded multi-round tool-calling & structured-output agent loop.
// It shares protocol history, budgets, and read-only tool enforcement across all
// domains while leaving prompts, tool implementations, and schemas to the caller.
func Run(ctx context.Context, p llm.Provider, input any, opts RunOptions) (RunResult, error) {
	if p == nil {
		return RunResult{ProviderFailure: "provider_unavailable"}, ErrProvider
	}
	opts.normalize()
	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()

	var out RunResult
	b, err := json.Marshal(input)
	if err != nil || len(b) > opts.MaxInputBytes {
		return out, ErrOutputInvalid
	}

	maxTokens := opts.MaxTokens
	req := llm.GenerateRequest{
		Model:       opts.Model,
		Prompt:      string(b),
		System:      opts.SystemPrompt,
		SchemaName:  opts.SchemaName,
		Tools:       opts.Tools.Specs(),
		JSONSchema:  opts.Schema,
		MaxTokens:   &maxTokens,
		Temperature: opts.Temperature,
	}

	seenCallIDs := map[string]bool{}
	toolCalls := 0

	repair := func(response llm.GenerateResult, reason string) bool {
		out.ValidationErrors = append(out.ValidationErrors, reason)
		if len(response.Content) <= opts.MaxOutputBytes {
			out.RejectedOutput = response.Content
			if len(out.RejectedOutputs) < 2 {
				out.RejectedOutputs = append(out.RejectedOutputs, response.Content)
			}
		}
		if out.Repairs >= opts.MaxRepairs || len(response.ToolCalls) > 0 || response.Content == "" {
			return false
		}
		out.Repairs++
		// Keep the same evidence and tool history; a format correction cannot run tools again.
		req.Tools = nil
		req.Prompt = string(b) + "\nThe previous final JSON failed structural validation: " + reason + ". Return corrected JSON only, matching the supplied schema exactly. Preserve all evidence limits; never invent facts, sources, scores or inputs to satisfy a required property. Use null, empty strings or [] only as permitted by the schema. Do not call tools."
		return true
	}

	for round := 0; round < opts.MaxRounds; round++ {
		out.Rounds++
		response, err := p.Generate(ctx, req)
		switch response.FinishReason {
		case "stop", "completed", "length", "incomplete", "tool_calls", "content_filter":
			out.FinishReason = response.FinishReason
		default:
			if response.FinishReason != "" {
				out.FinishReason = "unknown"
			}
		}
		out.InputTokens += response.InputTokens
		out.OutputTokens += response.OutputTokens

		if err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				out.ProviderFailure = "deadline_exceeded"
				return out, llm.ErrRequestTimeout
			}
			if errors.Is(err, llm.ErrRequestTimeout) {
				out.ProviderFailure = "request_timed_out"
				return out, err
			}
			if errors.Is(err, llm.ErrOutputLimit) {
				out.ProviderFailure = "output_token_limit"
				// One bounded continuation under the existing deadline; discard partial tool calls.
				if out.Repairs == 0 {
					out.Repairs++
					maxTokens = opts.ContinuationMaxTokens
					req.Tools = nil
					req.Prompt = string(b) + "\nThe previous generation exceeded its output token budget. Return concise final JSON matching the schema; do not call tools. Preserve uncertainty and existing evidence; omit optional unassessed items. Do not invent facts or sources."
					continue
				}
				return out, ErrOutputInvalid
			}
			if errors.Is(err, llm.ErrInvalidOutput) {
				reason := "structured output invalid"
				var detail *llm.SchemaValidationError
				if errors.As(err, &detail) {
					reason = detail.Error()
				}
				if repair(response, reason) {
					continue
				}
				return out, ErrOutputInvalid
			}
			out.ProviderFailure = classifyProviderFailure(err)
			return out, ErrProvider
		}

		if len(response.ToolCalls) == 0 {
			if len(response.Content) > opts.MaxOutputBytes {
				return out, ErrOutputInvalid
			}
			if opts.Schema != nil {
				var parsed any
				if strictjson.Decode([]byte(response.Content), &parsed) != nil {
					if repair(response, "$: invalid JSON or duplicate keys") {
						continue
					}
					return out, ErrOutputInvalid
				}
				if err := llm.ValidateJSON(response.Content, opts.Schema); err != nil {
					if repair(response, err.Error()) {
						continue
					}
					return out, ErrOutputInvalid
				}
			}
			raw := json.RawMessage(response.Content)
			if opts.Review != nil {
				issues := opts.Review(raw)
				if len(issues) > 24 {
					issues = issues[:24]
				}
				if len(issues) > 0 {
					out.ReviewIssues = issues
					reason := "evidence binding review: " + strings.Join(issues, "; ")
					if repair(response, reason) {
						continue
					}
				} else {
					out.ReviewIssues = nil
				}
			}
			out.Raw = raw
			return out, nil
		}

		// Tool execution is forbidden after entering repair mode.
		if out.Repairs > 0 {
			return out, ErrOutputInvalid
		}
		turn := llm.ToolTurn{
			Calls:            response.ToolCalls,
			ResponseItems:    response.ResponseItems,
			ReasoningContent: response.ReasoningContent,
		}
		for _, call := range response.ToolCalls {
			toolCalls++
			if toolCalls > opts.MaxToolCalls {
				return out, ErrBudgetExceeded
			}
			if call.ID == "" || seenCallIDs[call.ID] {
				return out, ErrOutputInvalid
			}
			seenCallIDs[call.ID] = true

			def, ok := opts.Tools.Lookup(call.Name)
			if !ok {
				return out, fmt.Errorf("%w: %s", ErrUnknownTool, call.Name)
			}
			argsRaw := strings.TrimSpace(call.Arguments)
			if argsRaw == "" {
				argsRaw = "{}"
			}
			if def.Spec.Parameters != nil {
				if err := llm.ValidateJSON(argsRaw, def.Spec.Parameters); err != nil {
					return out, ErrOutputInvalid
				}
			}
			value, execErr := def.Handler(ctx, json.RawMessage(argsRaw))
			if execErr != nil {
				out.Trace = append(out.Trace, Trace{CallID: call.ID, Tool: call.Name, Error: "tool failed"})
				return out, execErr
			}
			raw, marshalErr := json.Marshal(value)
			if marshalErr != nil || len(raw) > opts.MaxOutputBytes {
				return out, ErrOutputInvalid
			}
			out.Trace = append(out.Trace, Trace{CallID: call.ID, Tool: call.Name, Output: raw})
			turn.Outputs = append(turn.Outputs, llm.ToolOutput{CallID: call.ID, Output: string(raw)})
		}
		req.History = append(req.History, turn)
	}
	return out, ErrBudgetExceeded
}

func classifyProviderFailure(err error) string {
	if err == nil {
		return ""
	}
	switch err.Error() {
	case "model transport unavailable":
		return "transport_unavailable"
	case "model response unreadable":
		return "response_unreadable"
	case "model response malformed":
		return "response_malformed"
	case "model output incomplete":
		return "output_incomplete"
	case "model returned no choices":
		return "no_choices"
	case "incomplete tool call output":
		return "tool_output_incomplete"
	default:
		return "provider_request_failed"
	}
}
