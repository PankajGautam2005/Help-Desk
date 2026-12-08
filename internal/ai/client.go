// Package ai talks to a local Ollama server through its native HTTP API (/api/chat)
// and turns ticket context into validated triage suggestions.
package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

var (
	// ErrUnavailable means Ollama could not be reached (not running, wrong URL, network error).
	ErrUnavailable = errors.New("ollama unavailable")
	// ErrTimeout means Ollama did not answer within the configured timeout.
	ErrTimeout = errors.New("ollama request timed out")
	// ErrBadResponse means Ollama answered with an error status or an unreadable response.
	ErrBadResponse = errors.New("ollama returned an error")
	// ErrInvalidOutput means the model's answer was not valid JSON or failed validation.
	ErrInvalidOutput = errors.New("invalid model output")
)

const maxResponseBytes = 1 << 20 // 1 MiB

// Client calls Ollama's /api/chat endpoint.
type Client struct {
	baseURL string
	model   string
	timeout time.Duration
	http    *http.Client
}

// NewClient creates an Ollama client. timeout bounds each request.
func NewClient(baseURL, model string, timeout time.Duration) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		model:   model,
		timeout: timeout,
		http:    &http.Client{}, // per-request deadlines come from the context
	}
}

// Model returns the configured model name (recorded on AI drafts).
func (c *Client) Model() string { return c.model }

// ChatMessage is one message in an Ollama chat conversation.
type ChatMessage struct {
	Role    string `json:"role"` // "system", "user" or "assistant"
	Content string `json:"content"`
}

type chatRequest struct {
	Model    string         `json:"model"`
	Messages []ChatMessage  `json:"messages"`
	Stream   bool           `json:"stream"`
	Format   any            `json:"format,omitempty"`
	Options  map[string]any `json:"options,omitempty"`
}

type chatResponse struct {
	Model   string      `json:"model"`
	Message ChatMessage `json:"message"`
	Done    bool        `json:"done"`
	Error   string      `json:"error"`
}

// Chat sends a non-streaming chat request and returns the assistant's reply text.
// format may be nil, "json", or a JSON schema object that constrains the output.
func (c *Client) Chat(ctx context.Context, messages []ChatMessage, format any) (string, error) {
	payload, err := json.Marshal(chatRequest{
		Model:    c.model,
		Messages: messages,
		Stream:   false,
		Format:   format,
		// Low temperature: triage should be consistent, not creative.
		Options: map[string]any{"temperature": 0.2},
	})
	if err != nil {
		return "", fmt.Errorf("encode chat request: %w", err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.baseURL+"/api/chat", bytes.NewReader(payload))
	if err != nil {
		return "", fmt.Errorf("%w: build request: %v", ErrUnavailable, err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return "", c.classifyTransportError(ctx, reqCtx, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return "", c.classifyTransportError(ctx, reqCtx, err)
	}

	var out chatResponse
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(body))
		if json.Unmarshal(body, &out) == nil && out.Error != "" {
			msg = out.Error // e.g. "model 'llama3.1:8b' not found"
		}
		return "", fmt.Errorf("%w: status %d: %s", ErrBadResponse, resp.StatusCode, truncate(msg, 300))
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("%w: decode response: %v", ErrBadResponse, err)
	}
	if out.Error != "" {
		return "", fmt.Errorf("%w: %s", ErrBadResponse, truncate(out.Error, 300))
	}
	if !out.Done {
		return "", fmt.Errorf("%w: incomplete response", ErrBadResponse)
	}
	return out.Message.Content, nil
}

// classifyTransportError maps a failed request to ErrTimeout, a caller cancellation, or ErrUnavailable.
func (c *Client) classifyTransportError(parent, reqCtx context.Context, err error) error {
	switch {
	case parent.Err() != nil:
		// The caller gave up (e.g. server shutdown); report that rather than blaming Ollama.
		return fmt.Errorf("ollama request canceled: %w", parent.Err())
	case errors.Is(reqCtx.Err(), context.DeadlineExceeded):
		return fmt.Errorf("%w after %s", ErrTimeout, c.timeout)
	default:
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
