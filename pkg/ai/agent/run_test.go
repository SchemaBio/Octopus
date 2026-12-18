package agent

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/SchemaBio/Octopus/pkg/llm"
)

type fakeProvider struct {
	responses []struct {
		res llm.GenerateResult
		err error
	}
	idx int
}

func (f *fakeProvider) Capabilities(context.Context) (llm.ModelCapabilities, error) {
	return llm.ModelCapabilities{StructuredOutput: true, FunctionCalling: true}, nil
}

func (f *fakeProvider) Generate(_ context.Context, _ llm.GenerateRequest) (llm.GenerateResult, error) {
	if f.idx >= len(f.responses) {
		return llm.GenerateResult{}, errors.New("unexpected extra call")
	}
	item := f.responses[f.idx]
	f.idx++
	return item.res, item.err
}

func (f *fakeProvider) Stream(context.Context, llm.GenerateRequest) (<-chan llm.ModelEvent, error) {
	return nil, errors.New("not used")
}

func TestRunToolLoopAndBoundedReviewRepair(t *testing.T) {
	reg := NewToolRegistry()
	if err := reg.Register(ToolDef{
		Spec: llm.Tool{
			Name:        "lookup_evidence",
			Description: "Fetch fixed evidence snippet",
			Parameters:  EmptyArgsSchema(),
		},
		Handler: func(context.Context, json.RawMessage) (any, error) {
			return map[string]any{"source_id": "src_1"}, nil
		},
	}); err != nil {
		t.Fatalf("Register tool failed: %v", err)
	}

	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"verdict":   map[string]any{"type": "string"},
			"source_id": map[string]any{"type": "string"},
		},
		"required":             []string{"verdict", "source_id"},
		"additionalProperties": false,
	}

	fp := &fakeProvider{
		responses: []struct {
			res llm.GenerateResult
			err error
		}{
			{res: llm.GenerateResult{
				FinishReason: "tool_calls",
				ToolCalls:    []llm.ToolCall{{ID: "c1", Name: "lookup_evidence", Arguments: "{}"}},
				InputTokens:  20, OutputTokens: 10,
			}},
			{res: llm.GenerateResult{
				FinishReason: "stop",
				Content:      `{"verdict":"supported","source_id":"unknown_ref"}`,
				InputTokens:  30, OutputTokens: 15,
			}},
			{res: llm.GenerateResult{
				FinishReason: "stop",
				Content:      `{"verdict":"supported","source_id":"src_1"}`,
				InputTokens:  35, OutputTokens: 12,
			}},
		},
	}

	out, err := Run(context.Background(), fp, map[string]string{"target": "geneA"}, RunOptions{
		SystemPrompt: "Return evidence JSON.",
		Schema:       schema,
		Tools:        reg,
		Review: func(raw json.RawMessage) []string {
			var doc struct {
				SourceID string `json:"source_id"`
			}
			_ = json.Unmarshal(raw, &doc)
			if doc.SourceID != "src_1" {
				return []string{"unknown source_id"}
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if out.Rounds != 3 || out.Repairs != 1 || len(out.Trace) != 1 || len(out.ReviewIssues) != 0 {
		t.Fatalf("unexpected run metrics: %+v", out)
	}
	if out.InputTokens != 85 || out.OutputTokens != 37 {
		t.Fatalf("unexpected token accounting: in=%d out=%d", out.InputTokens, out.OutputTokens)
	}
}

func TestRunRejectsUnknownTool(t *testing.T) {
	reg := NewToolRegistry()
	fp := &fakeProvider{
		responses: []struct {
			res llm.GenerateResult
			err error
		}{
			{res: llm.GenerateResult{
				FinishReason: "tool_calls",
				ToolCalls:    []llm.ToolCall{{ID: "c1", Name: "shell_exec", Arguments: "{}"}},
			}},
		},
	}
	_, err := Run(context.Background(), fp, map[string]string{"x": "1"}, RunOptions{Tools: reg})
	if !errors.Is(err, ErrUnknownTool) {
		t.Fatalf("expected ErrUnknownTool, got %v", err)
	}
}
