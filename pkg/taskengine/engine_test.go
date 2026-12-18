package taskengine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SchemaBio/Octopus/pkg/config"
	"github.com/SchemaBio/Octopus/pkg/coremodel"
	"github.com/SchemaBio/Octopus/pkg/overlay"
	"github.com/SchemaBio/Octopus/pkg/sepiida"
)

type spyHooks struct {
	BaseHooks
	completed []string
}

func (s *spyHooks) OnTaskCompleted(_ context.Context, task *coremodel.Task) error {
	s.completed = append(s.completed, task.UUID)
	return nil
}

func TestEngineAdmitAndSepiidaReconcile(t *testing.T) {
	var gotProduct string
	ovSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotProduct = r.Header.Get("X-Product")
		_ = json.NewEncoder(w).Encode(overlay.TaskAdmissionResponse{Allowed: true})
	}))
	defer ovSrv.Close()

	sepSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(sepiida.WorkflowResponse{
			Workflow: sepiida.Workflow{UUID: "u-1", AgentID: "a-1", Status: sepiida.StatusSuccess},
		})
	}))
	defer sepSrv.Close()

	ov := overlay.NewClient(overlay.ClientConfig{Enabled: true, BaseURL: ovSrv.URL, Product: "somatic"})
	sep := sepiida.NewClient(sepSrv.URL, "query-key")
	hooks := &spyHooks{BaseHooks: BaseHooks{ProductName: "somatic"}}
	eng := NewEngine(nil, &config.Config{Product: "somatic"}, ov, sep, hooks)

	task := &coremodel.Task{ID: "t-1", UUID: "u-1", ExecutionAttemptID: "a-1", Status: coremodel.TaskStatusRunning}
	if err := eng.AdmitTask(context.Background(), overlay.AdmissionActionStart, overlay.Actor{UserID: 1}, task); err != nil {
		t.Fatalf("AdmitTask: %v", err)
	}
	if gotProduct != "somatic" {
		t.Fatalf("expected X-Product=somatic, got %q", gotProduct)
	}
	if err := eng.ReconcileTaskWithSepiida(context.Background(), task); err != nil {
		t.Fatalf("ReconcileTaskWithSepiida: %v", err)
	}
	if task.Status != coremodel.TaskStatusCompleted || len(hooks.completed) != 1 || hooks.completed[0] != "u-1" {
		t.Fatalf("unexpected reconcile state: status=%s completed=%v", task.Status, hooks.completed)
	}
}

func TestLifecyclePrimitivesAndSyncLoop(t *testing.T) {
	now := time.Now().UTC()
	recent := now.Add(-30 * time.Second)
	delayed := now.Add(-3 * time.Minute)
	old := now.Add(-10 * time.Minute)

	if got := NodeLiveness(&recent, now).State; got != "online" {
		t.Fatalf("expected online, got %q", got)
	}
	if got := NodeLiveness(&delayed, now).State; got != "delayed" {
		t.Fatalf("expected delayed, got %q", got)
	}
	if got := NodeLiveness(&old, now).State; got != "offline" {
		t.Fatalf("expected offline, got %q", got)
	}

	if got := AgentLiveness(&sepiida.AgentSession{LastCollectedAt: &recent, CollectionIntervalSeconds: 10}, now).State; got != "online" {
		t.Fatalf("expected agent online, got %q", got)
	}

	dir := t.TempDir()
	logPath := filepath.Join(dir, "task.log")
	if err := os.WriteFile(logPath, []byte("hello log"), 0600); err != nil {
		t.Fatal(err)
	}
	content, err := ReadTaskLogFile(dir, logPath)
	if err != nil || content != "hello log" {
		t.Fatalf("ReadTaskLogFile: content=%q err=%v", content, err)
	}

	sep := sepiida.NewClient("http://127.0.0.1:1", "k")
	eng := NewEngine(nil, &config.Config{Product: "germline"}, nil, sep, nil)
	ctx, cancel := context.WithCancel(context.Background())
	var ticks atomic.Int32
	wait := eng.StartSepiidaSyncLoop(ctx, 10*time.Millisecond, func(context.Context) {
		if ticks.Add(1) >= 2 {
			cancel()
		}
	})
	wait()
	if ticks.Load() < 2 {
		t.Fatalf("expected at least 2 sync ticks, got %d", ticks.Load())
	}
}
