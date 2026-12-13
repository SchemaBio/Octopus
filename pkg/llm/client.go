// Package llm provides an SSRF-hardened OpenAI-compatible chat completion client.
package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Message represents a chat completion role/content turn.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Client is a minimal OpenAI-compatible chat completion client with SSRF guards.
type Client struct {
	baseURL              string
	apiKey               string
	model                string
	http                 *http.Client
	allowPrivateEndpoint bool
}

// ClientOption configures optional LLM client behavior.
type ClientOption func(*Client)

// AllowPrivateEndpoints permits private/intranet or HTTP LLM endpoints when
// explicitly enabled by deployment configuration.
func AllowPrivateEndpoints(allow bool) ClientOption {
	return func(c *Client) {
		c.allowPrivateEndpoint = allow
		c.http = llmHTTPClient(allow)
	}
}

// NewClient creates a new LLM client. By default, only public HTTPS endpoints
// are permitted.
func NewClient(baseURL, apiKey, model string, opts ...ClientOption) *Client {
	c := &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		apiKey:  apiKey,
		model:   model,
		http:    llmHTTPClient(false),
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// SetHTTPClient overrides the underlying HTTP client (primarily for testing).
func (c *Client) SetHTTPClient(client *http.Client) {
	if client != nil {
		c.http = client
	}
}

type chatRequest struct {
	Model    string    `json:"model"`
	Messages []Message `json:"messages"`
	Stream   bool      `json:"stream"`
}

type chatResponse struct {
	Choices []struct {
		Message Message `json:"message"`
	} `json:"choices"`
}

type streamDelta struct {
	Choices []struct {
		Delta struct {
			Content string `json:"content"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
}

// Chat sends a non-streaming chat request and returns the assistant message.
func (c *Client) Chat(ctx context.Context, messages []Message) (string, error) {
	targetURL, err := c.chatCompletionsURL()
	if err != nil {
		return "", err
	}

	body, err := json.Marshal(chatRequest{
		Model:    c.model,
		Messages: messages,
		Stream:   false,
	})
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)

	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("LLM request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", fmt.Errorf("LLM returned %d: %s", resp.StatusCode, string(respBody))
	}

	var chatResp chatResponse
	if err := json.NewDecoder(resp.Body).Decode(&chatResp); err != nil {
		return "", err
	}
	if len(chatResp.Choices) == 0 {
		return "", fmt.Errorf("LLM returned no choices")
	}
	return chatResp.Choices[0].Message.Content, nil
}

// ChatStream sends a streaming chat request and calls onChunk for each delta.
func (c *Client) ChatStream(ctx context.Context, messages []Message, onChunk func(content string) error) error {
	targetURL, err := c.chatCompletionsURL()
	if err != nil {
		return err
	}

	body, err := json.Marshal(chatRequest{
		Model:    c.model,
		Messages: messages,
		Stream:   true,
	})
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("LLM request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("LLM returned %d: %s", resp.StatusCode, string(respBody))
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		data := strings.TrimPrefix(line, "data: ")
		if data == "[DONE]" {
			break
		}

		var delta streamDelta
		if err := json.Unmarshal([]byte(data), &delta); err != nil {
			continue
		}
		if len(delta.Choices) > 0 && delta.Choices[0].Delta.Content != "" {
			if err := onChunk(delta.Choices[0].Delta.Content); err != nil {
				return err
			}
		}
	}

	return scanner.Err()
}

func (c *Client) chatCompletionsURL() (string, error) {
	baseURL := strings.TrimRight(c.baseURL, "/")
	if baseURL == "" {
		return "", fmt.Errorf("LLM base URL is required")
	}
	targetURL := baseURL + "/chat/completions"
	if err := ValidateEndpoint(targetURL, c.allowPrivateEndpoint); err != nil {
		return "", err
	}
	return targetURL, nil
}

// ValidateEndpoint validates an outbound LLM URL according to the private endpoint policy.
func ValidateEndpoint(rawURL string, allowPrivate bool) error {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("invalid LLM base URL")
	}
	if u.User != nil {
		return fmt.Errorf("LLM base URL must not include user info")
	}
	if allowPrivate {
		if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
			return fmt.Errorf("LLM base URL must use http or https")
		}
		return nil
	}
	return ValidatePublicHTTPSEndpointWithResolver(rawURL, net.LookupIP)
}

// ValidatePublicHTTPSEndpointWithResolver validates a public HTTPS LLM URL using a custom resolver.
func ValidatePublicHTTPSEndpointWithResolver(rawURL string, lookup func(string) ([]net.IP, error)) error {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("invalid LLM base URL")
	}
	if u.User != nil {
		return fmt.Errorf("LLM base URL must not include user info")
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return fmt.Errorf("LLM base URL must use https")
	}

	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return fmt.Errorf("LLM base URL host is not allowed")
	}

	ips, err := lookup(host)
	if err != nil {
		return fmt.Errorf("failed to resolve LLM base URL host: %w", err)
	}
	if len(ips) == 0 {
		return fmt.Errorf("LLM base URL host did not resolve")
	}
	for _, ip := range ips {
		if !isPublicIP(ip) {
			return fmt.Errorf("LLM base URL must resolve to public IP addresses")
		}
	}
	return nil
}

func isPublicIP(ip net.IP) bool {
	if ip == nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() ||
		ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return false
	}
	return true
}

func llmHTTPClient(allowPrivate bool) *http.Client {
	client := &http.Client{
		Timeout: 5 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return http.ErrUseLastResponse
			}
			return ValidateEndpoint(req.URL.String(), allowPrivate)
		},
	}
	if !allowPrivate {
		client.Transport = &http.Transport{DialContext: llmDialContext}
	}
	return client
}

func llmDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}

	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("LLM base URL host did not resolve")
	}
	for _, ip := range ips {
		if !isPublicIP(ip.IP) {
			return nil, fmt.Errorf("LLM base URL must resolve to public IP addresses")
		}
	}

	dialer := &net.Dialer{Timeout: 10 * time.Second}
	for _, ip := range ips {
		return dialer.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
	}
	return nil, fmt.Errorf("LLM base URL must resolve to public IP addresses")
}
