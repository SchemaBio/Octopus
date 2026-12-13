package overlay

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ClientConfig configures the overlay control-plane client.
type ClientConfig struct {
	Enabled           bool
	BaseURL           string
	SharedSecret      string
	Product           string // e.g. "germline", "somatic"
	Timeout           time.Duration
	DispatchTimeout   time.Duration
	FailOpen          bool
	TaskAdmissionPath string
	TaskEventPath     string
	TaskDispatchPath  string
	TaskCancelPath    string
}

// HTTPError preserves the status returned by the trusted overlay so callers
// can expose actionable 402/409/502/503 responses.
type HTTPError struct {
	Status int
	Body   string
}

func (e *HTTPError) Error() string {
	if strings.TrimSpace(e.Body) == "" {
		return fmt.Sprintf("overlay returned HTTP %d", e.Status)
	}
	return fmt.Sprintf("overlay returned HTTP %d: %s", e.Status, strings.TrimSpace(e.Body))
}

// DeniedError represents a valid admission response whose policy decision was negative.
type DeniedError struct {
	Action string
	Reason string
}

func (e *DeniedError) Error() string {
	return fmt.Sprintf("overlay denied task %s: %s", e.Action, e.Reason)
}

// TransportError represents a network or ambiguous transport failure.
type TransportError struct{ Err error }

func (e *TransportError) Error() string {
	return fmt.Sprintf("overlay transport error: %v", e.Err)
}
func (e *TransportError) Unwrap() error { return e.Err }

// DispatchOutcomeUnknown reports whether no definitive HTTP rejection was
// received for a dispatch request, requiring callers to retain the same attempt.
func DispatchOutcomeUnknown(err error) bool {
	var transport *TransportError
	var response *HTTPError
	return errors.As(err, &transport) || (errors.As(err, &response) && (response.Status >= 500 || response.Status == 408 || response.Status == 429))
}

// Client sends signed control-plane requests to Cuttlefish/Squid.
type Client struct {
	cfg            ClientConfig
	client         *http.Client
	dispatchClient *http.Client
}

// NewClient constructs an overlay client, returning nil when overlay integration is disabled.
func NewClient(cfg ClientConfig) *Client {
	if !cfg.Enabled || strings.TrimSpace(cfg.BaseURL) == "" {
		return nil
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 5 * time.Second
	}
	dispatchTimeout := cfg.DispatchTimeout
	if dispatchTimeout <= 0 {
		dispatchTimeout = 30 * time.Second
	}
	if strings.TrimSpace(cfg.TaskAdmissionPath) == "" {
		cfg.TaskAdmissionPath = "/api/v1/overlay/tasks/admit"
	}
	if strings.TrimSpace(cfg.TaskEventPath) == "" {
		cfg.TaskEventPath = "/api/v1/overlay/tasks/events"
	}
	if strings.TrimSpace(cfg.TaskDispatchPath) == "" {
		cfg.TaskDispatchPath = "/api/v1/overlay/tasks/dispatch"
	}
	if strings.TrimSpace(cfg.TaskCancelPath) == "" {
		cfg.TaskCancelPath = "/api/v1/overlay/tasks/cancel"
	}
	return &Client{
		cfg:            cfg,
		client:         &http.Client{Timeout: cfg.Timeout},
		dispatchClient: &http.Client{Timeout: dispatchTimeout},
	}
}

// HTTPClient exposes the standard overlay HTTP client (e.g. for timeout tuning in tests).
func (c *Client) HTTPClient() *http.Client { return c.client }

// DispatchHTTPClient exposes the CVM dispatch HTTP client.
func (c *Client) DispatchHTTPClient() *http.Client { return c.dispatchClient }

func (c *Client) effectiveProduct(values ...string) string {
	for _, v := range values {
		if trimmed := strings.ToLower(strings.TrimSpace(v)); trimmed != "" {
			return trimmed
		}
	}
	return strings.ToLower(strings.TrimSpace(c.cfg.Product))
}

func (c *Client) AdmitTask(ctx context.Context, req TaskAdmissionRequest) error {
	if c == nil {
		return nil
	}
	if prod := c.effectiveProduct(req.Product, req.Task.Product); prod != "" {
		req.Product = prod
		req.Task.Product = prod
	}

	var resp TaskAdmissionResponse
	status, body, err := c.postJSON(ctx, c.cfg.TaskAdmissionPath, req.Product, req, &resp)
	if err != nil {
		if c.cfg.FailOpen {
			fmt.Printf("WARNING: overlay task admission failed open: %v\n", err)
			return nil
		}
		return fmt.Errorf("overlay task admission failed: %w", err)
	}
	if status < 200 || status >= 300 {
		if c.cfg.FailOpen {
			fmt.Printf("WARNING: overlay task admission returned %d and failed open: %s\n", status, strings.TrimSpace(string(body)))
			return nil
		}
		return &HTTPError{Status: status, Body: strings.TrimSpace(string(body))}
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	if !resp.Allowed {
		if resp.Reason == "" {
			resp.Reason = "request denied by overlay policy"
		}
		return &DeniedError{Action: req.Action, Reason: resp.Reason}
	}
	return nil
}

func (c *Client) EmitTaskEvent(ctx context.Context, req TaskEventRequest) error {
	if c == nil {
		return nil
	}
	if prod := c.effectiveProduct(req.Product, req.Task.Product); prod != "" {
		req.Product = prod
		req.Task.Product = prod
	}
	status, body, err := c.postJSON(ctx, c.cfg.TaskEventPath, req.Product, req, nil)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("overlay task event returned %d: %s", status, strings.TrimSpace(string(body)))
	}
	return nil
}

func (c *Client) DispatchCVMTask(ctx context.Context, req CVMDispatchRequest) (*CVMDispatchResponse, error) {
	if c == nil {
		return nil, fmt.Errorf("CVM dispatch requires an enabled overlay")
	}
	if prod := c.effectiveProduct(req.Product, req.Task.Product); prod != "" {
		req.Product = prod
		req.Task.Product = prod
	}
	var response CVMDispatchResponse
	status, body, err := c.postJSONWithClient(ctx, c.dispatchClient, c.cfg.TaskDispatchPath, req.Product, req, &response)
	if err != nil {
		return nil, &TransportError{Err: fmt.Errorf("CVM dispatch failed: %w", err)}
	}
	if status < 200 || status >= 300 {
		return nil, &HTTPError{Status: status, Body: strings.TrimSpace(string(body))}
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, &TransportError{Err: fmt.Errorf("CVM dispatch returned an empty success response")}
	}
	if response.Accepted && response.InstanceID == "" {
		state := strings.ToUpper(strings.TrimSpace(response.InstanceState))
		if state == "WAITING_QUOTA" || state == "WAITING_CAPACITY" || state == "DISPATCHING" {
			if req.AttemptID != "" && response.AttemptID != req.AttemptID {
				return nil, &TransportError{Err: fmt.Errorf("CVM dispatch returned a mismatched attempt_id")}
			}
			return &response, nil
		}
		if state == "LAUNCH_FAILED" || state == "TERMINATED" || state == "RECLAIMED" {
			return nil, fmt.Errorf("CVM execution attempt is already terminal: %s", state)
		}
		return nil, &TransportError{Err: fmt.Errorf("CVM dispatch returned an invalid accepted response")}
	}
	if !response.Accepted || response.InstanceID == "" {
		if response.Reason == "" {
			return nil, &TransportError{Err: fmt.Errorf("CVM dispatch returned an invalid rejection response")}
		}
		return nil, fmt.Errorf("%s", response.Reason)
	}
	if req.AttemptID != "" && response.AttemptID != req.AttemptID {
		return nil, &TransportError{Err: fmt.Errorf("CVM dispatch returned a mismatched attempt_id")}
	}
	return &response, nil
}

func (c *Client) CancelCVMTask(ctx context.Context, req CVMCancelRequest) error {
	if c == nil {
		return nil
	}
	if prod := c.effectiveProduct(req.Product); prod != "" {
		req.Product = prod
	}
	status, body, err := c.postJSON(ctx, c.cfg.TaskCancelPath, req.Product, req, nil)
	if err != nil {
		return fmt.Errorf("cancel CVM task failed: %w", err)
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("cancel CVM task returned %d: %s", status, strings.TrimSpace(string(body)))
	}
	return nil
}

func (c *Client) ChargeCredits(ctx context.Context, req CreditChargeRequest) (*CreditResponse, error) {
	if c == nil {
		return &CreditResponse{Allowed: true}, nil
	}
	if prod := c.effectiveProduct(req.Product); prod != "" {
		req.Product = prod
	}
	var resp CreditResponse
	status, body, err := c.postJSON(ctx, "/api/v1/overlay/credits/charge", req.Product, req, &resp)
	if err != nil {
		return nil, fmt.Errorf("overlay credit charge failed: %w", err)
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("overlay credit charge returned %d: %s", status, strings.TrimSpace(string(body)))
	}
	if !resp.Allowed {
		if resp.Reason == "" {
			resp.Reason = "credit charge denied"
		}
		return nil, fmt.Errorf("%s", resp.Reason)
	}
	return &resp, nil
}

func (c *Client) RefundCredits(ctx context.Context, req CreditRefundRequest) error {
	if c == nil {
		return nil
	}
	if prod := c.effectiveProduct(req.Product); prod != "" {
		req.Product = prod
	}
	status, body, err := c.postJSON(ctx, "/api/v1/overlay/credits/refund", req.Product, req, nil)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("overlay credit refund returned %d: %s", status, strings.TrimSpace(string(body)))
	}
	return nil
}

// LoadManagedStorage reads shared COS/S3 storage credentials from the overlay control plane.
// Returns (nil, nil) if the overlay returns 404 and fallbackBucketConfigured is true.
func (c *Client) LoadManagedStorage(ctx context.Context, fallbackBucketConfigured bool) (*ManagedStorageSettings, error) {
	if c == nil {
		return nil, nil
	}
	var managed ManagedStorageSettings
	status, _, err := c.postJSON(ctx, "/api/v1/overlay/config/storage", c.effectiveProduct(), struct{}{}, &managed)
	if err != nil {
		return nil, fmt.Errorf("could not load managed SaaS storage")
	}
	if status == http.StatusNotFound && fallbackBucketConfigured {
		return nil, nil
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("could not load managed SaaS storage (HTTP %d)", status)
	}
	if managed.Bucket == "" || managed.Region == "" || managed.SecretID == "" || managed.SecretKey == "" {
		return nil, fmt.Errorf("configure shared COS storage in Cuttlefish and apply the settings in the control plane")
	}
	return &managed, nil
}

// PostJSON sends a signed POST request to the overlay control plane, stamping
// the configured X-Product header automatically.
func (c *Client) PostJSON(ctx context.Context, path string, payload interface{}, out interface{}) (int, []byte, error) {
	return c.postJSONWithClient(ctx, c.client, path, c.effectiveProduct(), payload, out)
}

func (c *Client) postJSON(ctx context.Context, path, product string, payload interface{}, out interface{}) (int, []byte, error) {
	return c.postJSONWithClient(ctx, c.client, path, product, payload, out)
}

func (c *Client) postJSONWithClient(ctx context.Context, client *http.Client, path, product string, payload interface{}, out interface{}) (int, []byte, error) {
	endpoint, err := joinURL(c.cfg.BaseURL, path)
	if err != nil {
		return 0, nil, err
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if product != "" {
		req.Header.Set("X-Product", product)
	}
	if c.cfg.SharedSecret != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.SharedSecret)
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		req.Header.Set("X-Overlay-Timestamp", ts)
		req.Header.Set("X-Overlay-Signature", RequestMAC(c.cfg.SharedSecret, ts, body))
	}

	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()

	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if readErr != nil {
		return resp.StatusCode, nil, readErr
	}
	if out != nil && len(bytes.TrimSpace(respBody)) > 0 && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if err := json.Unmarshal(respBody, out); err != nil {
			return resp.StatusCode, respBody, err
		}
	}
	return resp.StatusCode, respBody, nil
}

// RequestMAC computes the HMAC-SHA256 request signature for overlay calls.
func RequestMAC(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func joinURL(baseURL, endpointPath string) (string, error) {
	base, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return "", err
	}
	if base.Scheme != "http" && base.Scheme != "https" {
		return "", fmt.Errorf("unsupported overlay URL scheme %q", base.Scheme)
	}
	pathURL, err := url.Parse(endpointPath)
	if err != nil {
		return "", err
	}
	if pathURL.IsAbs() {
		return pathURL.String(), nil
	}
	base.Path = strings.TrimRight(base.Path, "/") + "/" + strings.TrimLeft(endpointPath, "/")
	return base.String(), nil
}
