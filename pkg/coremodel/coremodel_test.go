package coremodel

import (
	"encoding/json"
	"testing"

	"github.com/SchemaBio/Octopus/pkg/overlay"
)

func TestExecutionOutboxStampsProduct(t *testing.T) {
	task := &Task{
		ID:                 "t-1",
		UUID:               "u-1",
		Name:               "somatic-run",
		Executor:           ExecutorCVM,
		ExternalOrgID:      "org-1",
		ExecutionAttemptID: "att-1",
		Version:            3,
		Status:             TaskStatusRunning,
		Product:            "somatic",
	}
	events := ExecutionOutboxEvents(task)
	if len(events) != 1 || events[0] != overlay.TaskEventRunning {
		t.Fatalf("unexpected events: %v", events)
	}
	outbox, err := NewExecutionOutbox(task, events[0], "")
	if err != nil {
		t.Fatalf("NewExecutionOutbox: %v", err)
	}
	var wire overlay.TaskEventRequest
	if err := json.Unmarshal([]byte(outbox.Payload), &wire); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if wire.Product != "somatic" || wire.Task.Product != "somatic" {
		t.Fatalf("expected product=somatic, got %q / %q", wire.Product, wire.Task.Product)
	}
}
