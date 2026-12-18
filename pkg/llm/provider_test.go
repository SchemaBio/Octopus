package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidateJSONAndUnwrapFence(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"status": map[string]any{"type": "string", "enum": []string{"ok", "fail"}},
			"score":  map[string]any{"type": []string{"integer", "null"}},
			"tags":   map[string]any{"type": "array", "uniqueItems": true, "items": map[string]any{"type": "string", "maxLength": 10}},
		},
		"required":             []string{"status", "score"},
		"additionalProperties": false,
	}

	fenced := "```json\n{\"status\":\"ok\",\"score\":100,\"tags\":[\"a\",\"b\"]}\n```"
	unwrapped := UnwrapJSONFence(fenced)
	if err := ValidateJSON(unwrapped, schema); err != nil {
		t.Fatalf("expected valid schema JSON to pass: %v", err)
	}
	if err := ValidateJSON(`{"status":"ok","score":null}`, schema); err != nil {
		t.Fatalf("expected nullable union field to pass: %v", err)
	}
	if err := ValidateJSON(`{"status":"ok","score":1.5}`, schema); err == nil {
		t.Fatal("expected non-integer float to fail integer schema")
	}
	if err := ValidateJSON(`{"status":"secret_value","score":1}`, schema); err == nil || strings.Contains(err.Error(), "secret_value") {
		t.Fatalf("expected enum error without leaking value, got: %v", err)
	}
	if err := ValidateJSON(`{"status":"ok","score":1,"tags":["x","x"]}`, schema); err == nil {
		t.Fatal("expected duplicate array item to fail uniqueItems")
	}
}

func TestProviderClientProtocolsAndStreaming(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		stream, _ := body["stream"].(bool)

		switch r.URL.Path {
		case "/responses":
			if stream {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"OK\"}\n\n")
				fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":5,\"output_tokens\":2}}}\n\n")
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "completed",
				"output": []any{map[string]any{"type": "message", "content": []any{map[string]any{"type": "output_text", "text": `{"ok":true}`}}}},
				"usage":  map[string]any{"input_tokens": 10, "output_tokens": 4},
			})
		case "/chat/completions":
			if stream {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"OK\"},\"finish_reason\":\"stop\"}]}\n\n")
				fmt.Fprint(w, "data: [DONE]\n\n")
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []any{map[string]any{"message": map[string]any{"content": `{"ok":true}`}, "finish_reason": "stop"}},
				"usage":   map[string]any{"prompt_tokens": 11, "completion_tokens": 5},
			})
		case "/messages":
			if r.Header.Get("x-api-key") == "" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if stream {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":8}}}\n\n")
				fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"OK\"}}\n\n")
				fmt.Fprint(w, "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":3}}\n\n")
				fmt.Fprint(w, "data: {\"type\":\"message_stop\"}\n\n")
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"stop_reason": "end_turn",
				"content":     []any{map[string]any{"type": "text", "text": `{"ok":true}`}},
				"usage":       map[string]any{"input_tokens": 12, "output_tokens": 6},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	for _, proto := range SupportedProtocols() {
		t.Run(string(proto), func(t *testing.T) {
			client, err := NewProviderClient(ProviderConfig{
				BaseURL:      srv.URL,
				APIKey:       "test-key",
				Model:        "test-model",
				Protocol:     proto,
				AllowPrivate: true,
			})
			if err != nil {
				t.Fatalf("NewProviderClient(%s) failed: %v", proto, err)
			}
			states := ProbeCapabilities(context.Background(), client)
			if states["connectivity"] != "supported" || states["structured_output"] != "supported" || states["streaming"] != "supported" || states["usage_reporting"] != "supported" {
				t.Fatalf("unexpected capabilities for %s: %+v", proto, states)
			}
		})
	}
}
