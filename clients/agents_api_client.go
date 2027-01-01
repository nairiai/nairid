package clients

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"nairid/models"
)

// NairidVersionHeader tells the backend this nairid reaches remote MCP servers through the Nairi
// agent MCP gateway, so MCP configs come without them.
const NairidVersionHeader = "X-Nairid-Version"

// NairiAgentMCPGatewayPath is the backend's agent MCP gateway endpoint.
const NairiAgentMCPGatewayPath = "/api/agents/mcp"

// AttachmentResponse represents the API response for fetching an attachment
type AttachmentResponse struct {
	ID   string `json:"id"`
	Data string `json:"data"` // Base64-encoded content
}

// ArtifactFile represents a file within an artifact
type ArtifactFile struct {
	Location     string `json:"location"`
	AttachmentID string `json:"attachmentId"`
}

// Artifact represents an agent artifact (rule, guideline, instruction)
type Artifact struct {
	Title       string         `json:"title"`
	Description string         `json:"description"`
	Type        string         `json:"type"`
	Files       []ArtifactFile `json:"files"`
}

// TokenResponse represents the API response for token operations
type TokenResponse struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
	EnvKey    string    `json:"env_key"`
}

// AgentsApiClient handles API requests to the Claude Control agents API
type AgentsApiClient struct {
	apiKey          string
	baseURL         string
	agentID         string
	client          *http.Client
	agentMCPGateway string // nairid version, sent once the agent uses the agent MCP gateway
}

// NewAgentsApiClient creates a new agents API client
func NewAgentsApiClient(apiKey, baseURL, agentID string) *AgentsApiClient {
	return &AgentsApiClient{
		apiKey:  apiKey,
		baseURL: baseURL,
		agentID: agentID,
		client: &http.Client{
			Timeout: 60 * time.Second,
		},
	}
}

// IsSelfHosted returns true if the API key indicates a self-hosted installation
// Self-hosted installations use the "ccagent_" prefix the backend issues, or "nairid_" or legacy "eksecd_"
func (c *AgentsApiClient) IsSelfHosted() bool {
	return strings.HasPrefix(c.apiKey, "nairid_") || strings.HasPrefix(c.apiKey, "eksecd_") || strings.HasPrefix(c.apiKey, "ccagent_")
}

// HasHostedKey returns true if the API key is the kind the backend makes for a hosted agent: "sys_".
func (c *AgentsApiClient) HasHostedKey() bool {
	return strings.HasPrefix(c.apiKey, "sys_")
}

// UseAgentMCPGateway makes MCP config downloads leave out the servers the Nairi agent MCP
// gateway serves.
func (c *AgentsApiClient) UseAgentMCPGateway(nairidVersion string) {
	c.agentMCPGateway = nairidVersion
}

// UsesAgentMCPGateway reports whether MCP config downloads leave out the servers the gateway serves.
func (c *AgentsApiClient) UsesAgentMCPGateway() bool {
	return c.agentMCPGateway != ""
}

// Copy asks as this client does, and changes to the copy's gateway use leave this one as it is.
func (c *AgentsApiClient) Copy() *AgentsApiClient {
	copied := *c
	return &copied
}

// Identity names the backend, agent and API key the client asks as, without the key itself.
func (c *AgentsApiClient) Identity() string {
	keyHash := sha256.Sum256([]byte(c.apiKey))
	return fmt.Sprintf("backend=%s agent=%s key=%s", c.baseURL, c.agentID, hex.EncodeToString(keyHash[:8]))
}

// MCPKeyResponse is the API response for an agent's key to the agent MCP gateway
type MCPKeyResponse struct {
	Key string `json:"key"`
}

// ErrAgentMCPUnreachable is a FetchMCPKey or ProbeAgentMCPGateway request that got no response.
var ErrAgentMCPUnreachable = errors.New("agent MCP request failed")

// AgentMCPStatusError is a non-2xx answer to FetchMCPKey or ProbeAgentMCPGateway.
type AgentMCPStatusError struct {
	Status int
	Body   string
}

func (e *AgentMCPStatusError) Error() string {
	return fmt.Sprintf("API returned status %d: %s", e.Status, e.Body)
}

// AgentMCPStatus is the HTTP status of an AgentMCPStatusError in err, or 0.
func AgentMCPStatus(err error) int {
	var statusErr *AgentMCPStatusError
	if !errors.As(err, &statusErr) {
		return 0
	}
	return statusErr.Status
}

// IsAgentMCPRouteNotFound is a 404 from the backend's router, a backend without the gateway.
// An edge 404 or the gateway's own JSON-RPC 404 has another body.
func IsAgentMCPRouteNotFound(err error) bool {
	var statusErr *AgentMCPStatusError
	if !errors.As(err, &statusErr) || statusErr.Status != http.StatusNotFound {
		return false
	}
	var body struct {
		Error *string `json:"error"`
	}
	return json.Unmarshal([]byte(statusErr.Body), &body) == nil && body.Error != nil
}

// IsManagedAgentMCPKey reports whether a FetchMCPKey answer is for a managed agent: a secret
// proxy placeholder, or the 400 older backends refuse a managed agent with. Other 400s, such as
// an unknown agent, say nothing about it.
func IsManagedAgentMCPKey(key string, err error) bool {
	if strings.HasPrefix(key, "CCASECRET_") {
		return true
	}
	var statusErr *AgentMCPStatusError
	if !errors.As(err, &statusErr) || statusErr.Status != http.StatusBadRequest {
		return false
	}
	var body struct {
		Error string `json:"error"`
	}
	return json.Unmarshal([]byte(statusErr.Body), &body) == nil &&
		body.Error == "managed agents get their MCP key from the secret proxy"
}

func agentMCPStatusError(resp *http.Response) error {
	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	return &AgentMCPStatusError{Status: resp.StatusCode, Body: string(bodyBytes)}
}

// FetchMCPKey fetches the agent's key for the Nairi agent MCP gateway: the key itself for a
// self-hosted agent, a placeholder its secret proxy fills for a managed one. Older backends
// answer 404, and backends without managed support answer 400 for managed agents.
func (c *AgentsApiClient) FetchMCPKey() (string, error) {
	req, err := http.NewRequest("GET", c.baseURL+"/api/agents/mcp-key", nil)
	if err != nil {
		return "", fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", c.apiKey))
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-AGENT-ID", c.agentID)

	resp, err := c.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrAgentMCPUnreachable, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return "", agentMCPStatusError(resp)
	}

	var keyResp MCPKeyResponse
	if err := json.NewDecoder(resp.Body).Decode(&keyResp); err != nil {
		return "", fmt.Errorf("failed to decode response: %w", err)
	}
	if keyResp.Key == "" {
		return "", fmt.Errorf("API returned an empty MCP key")
	}
	return keyResp.Key, nil
}

// ProbeAgentMCPGateway sends the gateway an MCP ping with key, to confirm it is there before
// MCP configs come without the servers it serves. With proxyURL the ping goes through that proxy,
// as the agent CLI's requests do.
func (c *AgentsApiClient) ProbeAgentMCPGateway(key, proxyURL string) error {
	return c.pingMCP(context.Background(), c.baseURL+NairiAgentMCPGatewayPath,
		map[string]string{"Authorization": "Bearer " + key}, proxyURL)
}

// ProbeSlackMCP asks the turn's Slack server, the way the agent CLI will, whether it answers for this turn.
func (c *AgentsApiClient) ProbeSlackMCP(ctx context.Context, server *SlackMCP) error {
	return c.pingMCP(ctx, server.URL, server.headersWith(server.Authorization), AgentHTTPProxy())
}

func (c *AgentsApiClient) pingMCP(ctx context.Context, address string, headers map[string]string, proxyURL string) error {
	body := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	req, err := http.NewRequestWithContext(ctx, "POST", address, body)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	if c.agentID != "" {
		req.Header.Set("X-AGENT-ID", c.agentID)
	}

	client := c.client
	if proxyURL != "" {
		proxy, err := url.Parse(proxyURL)
		if err != nil {
			return fmt.Errorf("invalid proxy URL: %w", err)
		}
		client = &http.Client{Timeout: c.client.Timeout, Transport: &http.Transport{Proxy: http.ProxyURL(proxy)}}
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrAgentMCPUnreachable, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	return agentMCPStatusError(resp)
}

// CheckSlackTurn returns what the backend wants the agent reminded of before its turn ends, or "".
func (c *AgentsApiClient) CheckSlackTurn(ctx context.Context, payload models.SlackTurnCheckPayload) (string, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal the turn check: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.baseURL+"/api/agents/slack-turn", bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")
	if c.agentID != "" {
		req.Header.Set("X-AGENT-ID", c.agentID)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("failed to check the turn: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("checking the turn: status %d", resp.StatusCode)
	}
	var answer struct {
		Reminder string `json:"reminder"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		return "", fmt.Errorf("failed to read the turn check: %w", err)
	}
	return answer.Reminder, nil
}

// AnswerFileRequest tells the backend what became of the files it asked for.
func (c *AgentsApiClient) AnswerFileRequest(
	ctx context.Context, requestID, jobID string, files []models.UploadedFile,
) error {
	body, err := json.Marshal(map[string]any{"job_id": jobID, "files": files})
	if err != nil {
		return fmt.Errorf("failed to marshal the uploaded files: %w", err)
	}
	address := c.baseURL + "/api/agents/file-requests/" + url.PathEscape(requestID)
	req, err := http.NewRequestWithContext(ctx, "POST", address, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/json")
	if c.agentID != "" {
		req.Header.Set("X-AGENT-ID", c.agentID)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrRequestFailed, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		return statusError(resp)
	}
	return nil
}

// FetchAttachment fetches an attachment by ID from the Claude Control API
func (c *AgentsApiClient) FetchAttachment(attachmentID string) (*AttachmentResponse, error) {
	url := fmt.Sprintf("%s/api/agents/attachments/%s", c.baseURL, attachmentID)

	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	// Add Bearer token authentication header
	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", c.apiKey))
	req.Header.Set("Accept", "application/json")
	if c.agentMCPGateway != "" {
		req.Header.Set(NairidVersionHeader, c.agentMCPGateway)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrRequestFailed, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, statusError(resp)
	}

	var attachmentResp AttachmentResponse
	if err := readJSON(resp, &attachmentResp); err != nil {
		return nil, err
	}

	return &attachmentResp, nil
}

// UploadAttachmentResponse represents the response from the upload attachment endpoint
type UploadAttachmentResponse struct {
	AttachmentID string `json:"attachment_id"`
}

// UploadAttachment uploads a file's content under its file name to the backend and returns the attachment ID
func (c *AgentsApiClient) UploadAttachment(
	ctx context.Context, fileName string, content io.Reader,
) (*UploadAttachmentResponse, error) {
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)

	part, err := writer.CreateFormFile("file", fileName)
	if err != nil {
		return nil, fmt.Errorf("failed to create form file: %w", err)
	}

	if _, err := io.Copy(part, content); err != nil {
		return nil, fmt.Errorf("failed to copy file content: %w", err)
	}

	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("failed to close multipart writer: %w", err)
	}

	url := fmt.Sprintf("%s/api/agents/attachments", c.baseURL)
	req, err := http.NewRequestWithContext(ctx, "POST", url, &buf)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", c.apiKey))
	req.Header.Set("Content-Type", writer.FormDataContentType())
	if c.agentID != "" {
		req.Header.Set("X-AGENT-ID", c.agentID)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrRequestFailed, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusCreated {
		return nil, statusError(resp)
	}

	var uploadResp UploadAttachmentResponse
	if err := readJSON(resp, &uploadResp); err != nil {
		return nil, err
	}

	return &uploadResp, nil
}

// FetchToken retrieves the current Anthropic token for the authenticated organization
func (c *AgentsApiClient) FetchToken() (*TokenResponse, error) {
	url := fmt.Sprintf("%s/api/agents/token", c.baseURL)

	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	// Add Bearer token authentication header
	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", c.apiKey))
	req.Header.Set("Accept", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to execute request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	// Check for successful response
	if resp.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("API returned status %d: %s", resp.StatusCode, string(bodyBytes))
	}

	// Parse response
	var tokenResp TokenResponse
	if err := json.NewDecoder(resp.Body).Decode(&tokenResp); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &tokenResp, nil
}

// EnvVarEntry represents a key-value environment variable from the API
type EnvVarEntry struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// EnvVarsResponse represents the API response for environment variables
type EnvVarsResponse struct {
	EnvVars []EnvVarEntry `json:"env_vars"`
}

// FetchEnvVars retrieves environment variables for the authenticated container
func (c *AgentsApiClient) FetchEnvVars() ([]EnvVarEntry, error) {
	url := fmt.Sprintf("%s/api/agents/env", c.baseURL)

	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", c.apiKey))
	req.Header.Set("Accept", "application/json")
	if c.agentID != "" {
		req.Header.Set("X-AGENT-ID", c.agentID)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to execute request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("API returned status %d: %s", resp.StatusCode, string(bodyBytes))
	}

	var envVarsResp EnvVarsResponse
	if err := json.NewDecoder(resp.Body).Decode(&envVarsResp); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return envVarsResp.EnvVars, nil
}

// ErrAgentReposNotFound is a 404 to the repo list, whatever its body: a backend from before the list.
var ErrAgentReposNotFound = errors.New("the backend has no repo list")

// maxAgentReposResponseBytes caps what is read of the repo list. Five repos fit in it many times over.
const maxAgentReposResponseBytes = 64 << 10

type agentReposResponse struct {
	Repos []struct {
		RepoURL string `json:"repo_url"`
	} `json:"repos"`
}

// FetchAgentRepos retrieves the GitHub repos of a hosted agent, as in github.com/acme/api, its home repo
// first. It follows no redirect, so the key is sent to the backend only, and neither the body nor the key
// is ever part of its error.
func (c *AgentsApiClient) FetchAgentRepos(ctx context.Context) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.baseURL+"/api/agents/repos", nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", c.apiKey))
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

	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrAgentReposNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("API returned status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAgentReposResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}
	if len(body) > maxAgentReposResponseBytes {
		return nil, fmt.Errorf("the repo list is larger than %d bytes", maxAgentReposResponseBytes)
	}
	var reposResp agentReposResponse
	if err := json.Unmarshal(body, &reposResp); err != nil {
		return nil, errors.New("the repo list is not the expected JSON")
	}

	repos := make([]string, 0, len(reposResp.Repos))
	for _, repo := range reposResp.Repos {
		repos = append(repos, repo.RepoURL)
	}
	return repos, nil
}

// ArtifactsResponse is the artifacts list, or NotModified when the backend confirmed the
// If-None-Match ETag. ETag is "" from a backend that sends none.
type ArtifactsResponse struct {
	Artifacts   []Artifact
	ETag        string
	NotModified bool
}

// FetchArtifacts retrieves the list of agent artifacts from the API. Given ifNoneMatch, a backend
// whose list still has that ETag answers 304 with no body.
func (c *AgentsApiClient) FetchArtifacts(ifNoneMatch string) (*ArtifactsResponse, error) {
	url := fmt.Sprintf("%s/api/agents/artifacts", c.baseURL)

	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	// Add Bearer token authentication header
	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", c.apiKey))
	req.Header.Set("Accept", "application/json")
	// Add X-AGENT-ID header for precise container lookup when multiple containers share API key
	if c.agentID != "" {
		req.Header.Set("X-AGENT-ID", c.agentID)
	}
	// Sent as on the attachment downloads: the ETag covers how the backend renders their MCP configs.
	if c.agentMCPGateway != "" {
		req.Header.Set(NairidVersionHeader, c.agentMCPGateway)
	}
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrRequestFailed, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotModified && ifNoneMatch != "" {
		return &ArtifactsResponse{ETag: ifNoneMatch, NotModified: true}, nil
	}

	if resp.StatusCode != http.StatusOK {
		return nil, statusError(resp)
	}

	var artifacts []Artifact
	if err := readJSON(resp, &artifacts); err != nil {
		return nil, err
	}

	return &ArtifactsResponse{Artifacts: artifacts, ETag: resp.Header.Get("ETag")}, nil
}

// ErrRequestFailed is a request that got no answer, or lost it halfway: a network error or a timeout.
var ErrRequestFailed = errors.New("failed to execute request")

// maxStatusErrorBody caps what a StatusError keeps of the body. An edge's error page is many times this.
const maxStatusErrorBody = 1024

func statusError(resp *http.Response) *StatusError {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxStatusErrorBody))
	return &StatusError{
		Code: resp.StatusCode, Body: string(body),
		RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), time.Now()),
	}
}

// readJSON decodes the body into v. A body cut off on the way is ErrRequestFailed; one that arrived whole but
// is not the expected JSON is not.
func readJSON(resp *http.Response, v any) error {
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("%w: reading the response: %w", ErrRequestFailed, err)
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("failed to decode response: %w", err)
	}
	return nil
}

// maxRetryAfter bounds a Retry-After, so a huge one can't overflow.
const maxRetryAfter = 24 * time.Hour

// parseRetryAfter is the wait a Retry-After header asks for, in seconds or as an HTTP date. 0 when there is
// none or it can't be read.
func parseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		return time.Duration(min(max(seconds, 0), int64(maxRetryAfter/time.Second))) * time.Second
	}
	when, err := http.ParseTime(value)
	if err != nil {
		return 0
	}
	return min(max(when.Sub(now), 0), maxRetryAfter)
}

// AgentJobsResponse represents the response from GET /api/agents/jobs
type AgentJobsResponse struct {
	Jobs []AgentJob `json:"jobs"`
}

// AgentJob represents a job assigned to the agent
type AgentJob struct {
	ID           string            `json:"id"`
	JobType      string            `json:"job_type"`
	Mode         string            `json:"mode"`
	Title        *string           `json:"title"`
	CreatedAt    time.Time         `json:"created_at"`
	Messages     []AgentJobMessage `json:"messages"`
	SystemPrompt string            `json:"system_prompt,omitempty"`
	// See StartConversationPayload for the meaning of these.
	ReasoningEffort      string `json:"reasoning_effort,omitempty"`
	ReasoningEffortModel string `json:"reasoning_effort_model,omitempty"`
	SessionTimeoutMs     int64  `json:"session_timeout_ms,omitempty"`
	// A stop the backend asked for and has not heard back about; see StopTurnPayload.
	StopRequested   bool   `json:"stop_requested,omitempty"`
	StopRequestedBy string `json:"stop_requested_by,omitempty"`
	StopRequestedAt string `json:"stop_requested_at,omitempty"`
}

// AgentJobMessage represents a message within an agent job
type AgentJobMessage struct {
	ID        string          `json:"id"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"created_at"`
}

// FetchAgentJobs retrieves active jobs and unacked messages for the authenticated agent
func (c *AgentsApiClient) FetchAgentJobs() (*AgentJobsResponse, error) {
	url := fmt.Sprintf("%s/api/agents/jobs", c.baseURL)

	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", c.apiKey))
	req.Header.Set("Accept", "application/json")
	if c.agentID != "" {
		req.Header.Set("X-AGENT-ID", c.agentID)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to execute request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("API returned status %d: %s", resp.StatusCode, string(bodyBytes))
	}

	var jobsResp AgentJobsResponse
	if err := json.NewDecoder(resp.Body).Decode(&jobsResp); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return &jobsResp, nil
}

// AckMessage acknowledges a message has been processed
func (c *AgentsApiClient) AckMessage(messageID string) error {
	url := fmt.Sprintf("%s/api/agents/messages/%s/ack", c.baseURL, messageID)

	req, err := http.NewRequest("POST", url, nil)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", c.apiKey))
	if c.agentID != "" {
		req.Header.Set("X-AGENT-ID", c.agentID)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to execute request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("API returned status %d: %s", resp.StatusCode, string(bodyBytes))
	}

	return nil
}

// SubmitMessage sends an agent response message via HTTP
func (c *AgentsApiClient) SubmitMessage(msg models.BaseMessage) error {
	url := fmt.Sprintf("%s/api/agents/messages", c.baseURL)

	body, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("failed to marshal message: %w", err)
	}

	req, err := http.NewRequest("POST", url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", c.apiKey))
	req.Header.Set("Content-Type", "application/json")
	if c.agentID != "" {
		req.Header.Set("X-AGENT-ID", c.agentID)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to execute request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(resp.Body)
		return &StatusError{Code: resp.StatusCode, Body: string(bodyBytes)}
	}

	return nil
}

// StatusError is a non-200 answer from the backend.
type StatusError struct {
	Code       int
	Body       string
	RetryAfter time.Duration // what its Retry-After header asks for, 0 without one
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("API returned status %d: %s", e.Code, e.Body)
}

// Transient reports whether the answer can change on its own: a 429 or a 5xx.
func (e *StatusError) Transient() bool {
	return e.Code == http.StatusTooManyRequests || e.Code >= http.StatusInternalServerError
}

// Permanent reports whether resending the same request can never succeed.
func (e *StatusError) Permanent() bool {
	switch e.Code {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusGone, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return true
	}
	return false
}
