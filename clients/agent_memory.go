package clients

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

var (
	// ErrAgentMemoryNotFound is a 404 to a memory route: a backend from before agent memory.
	ErrAgentMemoryNotFound = errors.New("the backend has no agent memory")
	// ErrAgentMemoryOtherAgent says the uploaded files belong to another agent than the key does.
	ErrAgentMemoryOtherAgent = errors.New("the memory on disk belongs to another agent")
)

// maxAgentMemoryResponseBytes caps what is read of a memory answer: 5 MB of text, which JSON can make longer.
const maxAgentMemoryResponseBytes = 48 << 20

// AgentMemory is an agent's whole memory, or NotModified when the backend confirmed the ETag.
type AgentMemory struct {
	AgentID     string            `json:"agent_id"`
	Enabled     bool              `json:"enabled"`
	Revision    int64             `json:"revision"`
	Files       []AgentMemoryFile `json:"files"`
	ETag        string            `json:"-"`
	NotModified bool              `json:"-"`
}

type AgentMemoryFile struct {
	Path     string `json:"path"`
	Revision int64  `json:"revision"`
	Content  string `json:"content"`
	Deleted  bool   `json:"deleted"`
}

const (
	AgentMemoryWrite  = "write"
	AgentMemoryDelete = "delete"

	AgentMemoryApplied  = "applied"
	AgentMemoryConflict = "conflict"
	AgentMemoryTooLarge = "too_large"
	AgentMemoryInvalid  = "invalid"
)

type AgentMemoryChange struct {
	Op           string  `json:"op"`
	Path         string  `json:"path"`
	BaseRevision int64   `json:"base_revision"`     // 0 for a new file
	Content      *string `json:"content,omitempty"` // set on every write, also of an empty file, and nil on a delete
}

// Text is the file's new text, or "" for a delete.
func (c AgentMemoryChange) Text() string {
	if c.Content == nil {
		return ""
	}
	return *c.Content
}

type AgentMemoryUpload struct {
	AgentID       string              `json:"agent_id"`
	SinceRevision int64               `json:"since_revision"`
	JobIDs        []string            `json:"job_ids"`
	Changes       []AgentMemoryChange `json:"changes"`
}

type AgentMemoryUploadResult struct {
	Path     string `json:"path"`
	Status   string `json:"status"`
	Revision int64  `json:"revision"` // the file's revision after the call
}

type AgentMemoryUploadResponse struct {
	Enabled  bool                      `json:"enabled"`
	Revision int64                     `json:"revision"`
	Results  []AgentMemoryUploadResult `json:"results"`
	Files    []AgentMemoryFile         `json:"files"`
}

// FetchAgentMemory gets the agent's memory. etag is the last ETag the backend sent, or "".
func (c *AgentsApiClient) FetchAgentMemory(ctx context.Context, etag string) (*AgentMemory, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/agents/memory", nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	memory := &AgentMemory{}
	resp, err := c.doMemoryRequest(req, memory)
	if err != nil {
		return nil, err
	}
	memory.ETag = resp.Header.Get("ETag")
	memory.NotModified = resp.StatusCode == http.StatusNotModified
	return memory, nil
}

// UploadAgentMemory sends local changes. The answer also holds what changed in Nairi since SinceRevision.
func (c *AgentsApiClient) UploadAgentMemory(
	ctx context.Context, upload AgentMemoryUpload,
) (*AgentMemoryUploadResponse, error) {
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(upload); err != nil {
		return nil, fmt.Errorf("failed to encode memory changes: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/agents/memory/changes", &body)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	answer := &AgentMemoryUploadResponse{}
	if _, err := c.doMemoryRequest(req, answer); err != nil {
		return nil, err
	}
	return answer, nil
}

// doMemoryRequest follows no redirect, so the key and the memory go to the backend only, and its errors hold
// neither.
func (c *AgentsApiClient) doMemoryRequest(req *http.Request, into any) (*http.Response, error) {
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Accept", "application/json")
	if c.agentID != "" {
		req.Header.Set("X-AGENT-ID", c.agentID)
	}
	client := &http.Client{
		Transport: c.client.Transport,
		Timeout:   c.client.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to execute request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotModified && req.Header.Get("If-None-Match") != "" {
		return resp, nil
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrAgentMemoryNotFound
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAgentMemoryResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}
	if resp.StatusCode == http.StatusConflict {
		var refusal struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(body, &refusal) == nil && refusal.Code == "agent_changed" {
			return nil, ErrAgentMemoryOtherAgent
		}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("API returned status %d", resp.StatusCode)
	}
	if len(body) > maxAgentMemoryResponseBytes {
		return nil, fmt.Errorf("the memory is larger than %d bytes", maxAgentMemoryResponseBytes)
	}
	if err := json.Unmarshal(body, into); err != nil {
		return nil, errors.New("the memory is not the expected JSON")
	}
	return resp, nil
}
