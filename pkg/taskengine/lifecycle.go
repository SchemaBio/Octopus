package taskengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/SchemaBio/Octopus/pkg/config"
	"github.com/SchemaBio/Octopus/pkg/coremodel"
	"github.com/SchemaBio/Octopus/pkg/overlay"
	"github.com/SchemaBio/Octopus/pkg/pathsafe"
	"github.com/SchemaBio/Octopus/pkg/sepiida"
)

const (
	MaxTaskLogBytes      = 2 << 20
	CVMQueuePausedReason = "CVM_QUEUE_PAUSED"
)

// Kill terminates and unregisters an active local process for taskUUID if present.
func (r *ProcessRegistry) Kill(taskUUID string) bool {
	if r == nil || taskUUID == "" {
		return false
	}
	r.mu.Lock()
	cmd, ok := r.running[taskUUID]
	if ok {
		delete(r.running, taskUUID)
	}
	r.mu.Unlock()
	if ok && cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	return ok
}

// EmitTaskEvent delivers one lifecycle event to the overlay control plane,
// stamping Product when missing.
func (e *Engine) EmitTaskEvent(ctx context.Context, req overlay.TaskEventRequest) error {
	if e == nil || e.overlay == nil {
		return nil
	}
	if req.Product == "" && e.Product() != "" {
		req.Product = e.Product()
	}
	if req.Task.Product == "" && e.Product() != "" {
		req.Task.Product = e.Product()
	}
	return e.overlay.EmitTaskEvent(ctx, req)
}

// StartSepiidaSyncLoop runs a periodic Sepiida reconciliation loop managed by
// the Engine and returns a wait callback for graceful shutdown.
func (e *Engine) StartSepiidaSyncLoop(ctx context.Context, interval time.Duration, syncOnce func(context.Context)) func() {
	if e == nil || e.sepiida == nil || syncOnce == nil {
		return func() {}
	}
	if interval <= 0 {
		interval = 30 * time.Second
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				syncOnce(ctx)
			}
		}
	}()
	return func() { <-done }
}

// ValidateTemplateName rejects path traversal or empty workflow template names.
func ValidateTemplateName(name string) error {
	if name == "" {
		return fmt.Errorf("template is required")
	}
	if name != filepath.Base(name) || strings.Contains(name, `\`) || name == "." || name == ".." {
		return fmt.Errorf("invalid template name")
	}
	return nil
}

// LocalExecutorPath returns the MiniWDL binary path configured for executor.
func LocalExecutorPath(cfg *config.Config, executor coremodel.ExecutorType) string {
	if cfg == nil {
		return ""
	}
	switch executor {
	case coremodel.ExecutorSlurm:
		return cfg.Task.MiniWDLSlurmPath
	case coremodel.ExecutorLSF:
		return cfg.Task.MiniWDLLSFPath
	default:
		return cfg.Task.MiniWDLPath
	}
}

// LocalExecutorConfigFile resolves the MiniWDL config file for executor.
func LocalExecutorConfigFile(cfg *config.Config, executor coremodel.ExecutorType) string {
	if cfg == nil {
		return ""
	}
	cfgName := "local.cfg"
	switch executor {
	case coremodel.ExecutorSlurm:
		cfgName = "slurm.cfg"
	case coremodel.ExecutorLSF:
		cfgName = "lsf.cfg"
	}
	return filepath.Join(cfg.Task.TemplateDir, "conf", cfgName)
}

// MiniWDLCommand constructs the OS command to execute a WDL workflow locally.
func MiniWDLCommand(cfg *config.Config, executor coremodel.ExecutorType, template, configFile, taskUUID, inputFile string) *exec.Cmd {
	return exec.Command(
		LocalExecutorPath(cfg, executor), "run",
		filepath.Join(cfg.Task.TemplateDir, template+".wdl"),
		"-p", cfg.Task.TemplateDir,
		"--cfg", configFile,
		"-i", inputFile,
		"-d", filepath.Join(cfg.Task.OutputDir, taskUUID),
	)
}

// ResolveRegularFileInsideBase verifies path resolves to a regular file inside base.
func ResolveRegularFileInsideBase(base, path string) (string, error) {
	pathEval, err := pathsafe.ResolveExistingWithin(base, path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(pathEval)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("file is not regular")
	}
	return pathEval, nil
}

// ReadTaskLogFile safely reads up to MaxTaskLogBytes of a task log file under base.
func ReadTaskLogFile(base, path string) (string, error) {
	safePath, err := ResolveRegularFileInsideBase(base, path)
	if err != nil {
		return "", err
	}
	f, err := os.Open(safePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxTaskLogBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) > MaxTaskLogBytes {
		return "", fmt.Errorf("log file exceeds maximum size of %d MB", MaxTaskLogBytes>>20)
	}
	return string(data), nil
}

// NodeLiveness classifies bootstrap/node heartbeat recency.
func NodeLiveness(lastSeen *time.Time, now time.Time) *coremodel.Liveness {
	status := &coremodel.Liveness{State: "unknown", LastSeenAt: lastSeen}
	if lastSeen == nil {
		return status
	}
	age := now.Sub(*lastSeen)
	switch {
	case age <= 2*time.Minute:
		status.State = "online"
	case age <= 5*time.Minute:
		status.State = "delayed"
	default:
		status.State = "offline"
	}
	return status
}

// AgentLiveness classifies Sepiida Agent collection recency.
func AgentLiveness(session *sepiida.AgentSession, now time.Time) *coremodel.AgentLiveness {
	if session == nil {
		return &coremodel.AgentLiveness{State: "legacy/unknown"}
	}
	result := &coremodel.AgentLiveness{
		LastCollectedAt:    session.LastCollectedAt,
		LastProgressPushAt: session.LastProgressPushAt,
		CollectionStatus:   session.LastCollectionStatus,
		ErrorCode:          session.LastErrorCode,
	}
	if session.LastCollectedAt == nil {
		result.State = "legacy/unknown"
		return result
	}
	interval := time.Duration(session.CollectionIntervalSeconds) * time.Second
	onlineThreshold := 45 * time.Second
	if interval*3 > onlineThreshold {
		onlineThreshold = interval * 3
	}
	delayedThreshold := 2 * time.Minute
	if interval*8 > delayedThreshold {
		delayedThreshold = interval * 8
	}
	age := now.Sub(*session.LastCollectedAt)
	switch {
	case age <= onlineThreshold:
		result.State = "online"
	case age <= delayedThreshold:
		result.State = "delayed"
	default:
		result.State = "offline"
	}
	return result
}

func CVMPhaseNeedsSubmission(phase string) bool {
	switch strings.ToLower(strings.TrimSpace(phase)) {
	case "dispatching", "waiting_quota", "waiting_capacity":
		return true
	default:
		return false
	}
}

func CVMAttemptStateTerminal(state string) bool {
	switch strings.ToUpper(strings.TrimSpace(state)) {
	// A stopped or failed cloud state is still an existing resource until
	// Squid confirms asynchronous destruction. Only these states release
	// the execution slot and permit a new attempt.
	case "TERMINATED", "RECLAIMED", "LAUNCH_FAILED":
		return true
	default:
		return false
	}
}

func CVMTerminalTaskStatus(status coremodel.TaskStatus) bool {
	switch status {
	case coremodel.TaskStatusCompleted, coremodel.TaskStatusPendingInterpretation, coremodel.TaskStatusFailed, coremodel.TaskStatusCancelled:
		return true
	default:
		return false
	}
}

func CVMDispatchVMStatus(status string) bool {
	switch strings.ToUpper(strings.TrimSpace(status)) {
	case "DISPATCHING", "WAITING_QUOTA", "WAITING_CAPACITY":
		return true
	default:
		return false
	}
}

func CVMDispatchQueuePaused(err error) bool {
	var httpErr *overlay.HTTPError
	if !errors.As(err, &httpErr) || httpErr.Status != http.StatusBadGateway {
		return false
	}
	var response overlay.CVMDispatchResponse
	return json.Unmarshal([]byte(httpErr.Body), &response) == nil && !response.Accepted &&
		response.Reason == "new execution submissions are temporarily paused"
}
