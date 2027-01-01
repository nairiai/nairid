package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cenkalti/backoff/v4"
	"github.com/gammazero/workerpool"
	"github.com/jessevdk/go-flags"
	"github.com/zishang520/socket.io/clients/socket/v3"
	"github.com/zishang520/socket.io/v3/pkg/types"

	"nairid/clients"
	claudeclient "nairid/clients/claude"
	codexclient "nairid/clients/codex"
	opencodeclient "nairid/clients/opencode"
	"nairid/core"
	"nairid/core/env"
	"nairid/core/log"
	"nairid/core/socketio"
	"nairid/core/wake"
	"nairid/handlers"
	"nairid/memory"
	"nairid/models"
	"nairid/services"
	claudeservice "nairid/services/claude"
	codexservice "nairid/services/codex"
	opencodeservice "nairid/services/opencode"
	"nairid/usecases"
	"nairid/utils"
)

type CmdRunner struct {
	messageHandler  *handlers.MessageHandler
	messageSender   *handlers.MessageSender
	connectionState *handlers.ConnectionState
	gitUseCase      *usecases.GitUseCase
	cliAgent        services.CLIAgent
	appState        *models.AppState
	rotatingWriter  *log.RotatingWriter
	daemonLogsDir   string
	envManager      *env.EnvManager
	agentID         string
	agentsApiClient *clients.AgentsApiClient
	mcpConfig       *agentMCPConfig
	memorySyncer    *memory.Syncer
	agentRepos      []usecases.RepoName // from --repo or the backend, home first; nil while it has only its start repo
	repoFolders     []repoFolder        // from two or more --repo, home first
	jobFolders      *usecases.AgentJobFolders
	// configRefreshMu runs one refresh at a time, so a slow env response can't overwrite a newer one.
	configRefreshMu   sync.Mutex
	wsURL             string
	nairiAPIKey       string
	instanceNamespace string // per-instance namespace for path isolation
	dirLock           *utils.DirLock
	repoLock          *utils.DirLock
	namespaceLock     *utils.DirLock

	// Persistent worker pools reused across reconnects
	blockingWorkerPool *workerpool.WorkerPool
	instantWorkerPool  *workerpool.WorkerPool

	// Job dispatcher for per-job message sequencing
	dispatcher *handlers.JobDispatcher

	// Message poller for HTTP redundancy
	messagePoller *handlers.MessagePoller

	// woke tells the connection loop the machine woke from a pause; it holds at most one wake.
	woke chan struct{}

	idleReporter *handlers.IdleReporter

	startup startupReport

	// Worktree pool for fast worktree acquisition
	poolCtx    context.Context
	poolCancel context.CancelFunc
}

// validateModelForAgent checks if the specified model is compatible with the chosen agent
func validateModelForAgent(agentType, model string) error {
	// If no model specified, it's valid for all agents (they'll use defaults)
	if model == "" {
		return nil
	}

	switch agentType {
	case "claude":
		// Claude accepts model aliases (sonnet, haiku, opus) or full model names
		// No specific validation needed - Claude CLI will handle invalid model names
	case "codex":
		// Codex accepts any model string (default: gpt-6.1-sol)
		// No specific validation needed as it's flexible
	case "opencode":
		// OpenCode expects provider/model format (default: opencode/claude-sonnet-5-5)
		if !strings.Contains(model, "/") {
			return fmt.Errorf("--model '%s' is not valid for opencode agent (expected format: provider/model, e.g., opencode/claude-sonnet-5-5)", model)
		}
	default:
		return fmt.Errorf("unknown agent type: %s", agentType)
	}

	return nil
}

// fetchAndSetToken fetches the token from API and sets it as environment variable
func fetchAndSetToken(agentsApiClient *clients.AgentsApiClient, envManager *env.EnvManager) error {
	// Skip token operations for self-hosted installations
	if agentsApiClient.IsSelfHosted() {
		log.Info("🏠 Self-hosted installation detected, skipping token fetch")
		return nil
	}

	// Skip token operations when running with secret proxy (managed container mode)
	// In this mode, the secret proxy handles token fetching and injection via HTTP MITM.
	if clients.AgentHTTPProxy() != "" {
		log.Info("🔒 Secret proxy mode detected, skipping token fetch (proxy handles secrets)")
		return nil
	}

	log.Info("🔑 Fetching Anthropic token from API...")

	tokenResp, err := agentsApiClient.FetchToken()
	if err != nil {
		return fmt.Errorf("failed to fetch token: %w", err)
	}

	// Set the token as environment variable using EnvManager
	if err := envManager.Set(tokenResp.EnvKey, tokenResp.Token); err != nil {
		return fmt.Errorf("failed to set environment variable %s: %w", tokenResp.EnvKey, err)
	}

	log.Info("✅ Successfully fetched and set token (env key: %s, expires: %s)",
		tokenResp.EnvKey, tokenResp.ExpiresAt.Format(time.RFC3339))

	return nil
}

// fetchAndApplyEnvVars fetches environment variables from the API and sets them via EnvManager.
func fetchAndApplyEnvVars(agentsApiClient *clients.AgentsApiClient, envManager *env.EnvManager) error {
	log.Info("🔧 Fetching environment variables from API...")

	envVars, err := agentsApiClient.FetchEnvVars()
	if err != nil {
		return fmt.Errorf("failed to fetch env vars: %w", err)
	}

	vars := make(map[string]string, len(envVars))
	for _, ev := range envVars {
		vars[ev.Key] = ev.Value
		log.Info("🔧 Set environment variable: %s", ev.Key)
	}
	// Still applied when empty: a refresh must drop the keys the backend removed.
	if err := envManager.ApplyBackendVars(vars); err != nil {
		return fmt.Errorf("failed to apply env vars: %w", err)
	}

	log.Info("🔧 Applied %d environment variable(s)", len(envVars))
	return nil
}

// agentMCPEnv is what the MCP setup and the artifact download read from the environment, which the
// backend's env vars can change.
func agentMCPEnv() string {
	return strings.Join([]string{clients.AgentHTTPProxy(), os.Getenv("HOME"), os.Getenv("USERPROFILE")}, "\x00")
}

// agentMCPStart is the MCP setup and the artifact download of a start, run beside the env var fetch.
type agentMCPStart struct {
	client     *clients.AgentsApiClient
	apiBaseURL string
	agentID    string
	env        string // agentMCPEnv when it started
	setup      agentMCPSetup
	step       *startupStep
	// How long the last run took, for the start's report.
	mcpTook          time.Duration
	artifactsTook    time.Duration
	artifactsCached  bool
	artifactsKept    bool      // the download failed, and the start goes on with the last one
	artifactsRetryAt time.Time // when the backend asked a kept download to be tried again, if it did
}

func startAgentMCPAndArtifacts(agentsApiClient *clients.AgentsApiClient, apiBaseURL, agentID string) *agentMCPStart {
	start := &agentMCPStart{client: agentsApiClient, apiBaseURL: apiBaseURL, agentID: agentID, env: agentMCPEnv()}
	start.step = startStartupStep(start.run)
	return start
}

func (s *agentMCPStart) run() error {
	started := time.Now()
	s.setup = setupAgentMCP(s.client, s.apiBaseURL, s.agentID)
	s.mcpTook = time.Since(started)
	started = time.Now()
	var err error
	s.artifactsCached, err = fetchAndStoreArtifacts(s.client, s.setup)
	s.artifactsKept = err != nil && keepLastArtifacts(s.client, s.setup, err)
	s.artifactsTook = time.Since(started)
	if s.artifactsKept {
		s.artifactsRetryAt = artifactsRetryDeadline(err)
		return nil
	}
	return err
}

// wait returns the MCP setup once its artifacts are in. Call it after the env vars are applied: if they
// changed what the setup read, it sets up again, as a start that fetched the env vars first would.
func (s *agentMCPStart) wait() (agentMCPSetup, error) {
	err := s.step.wait()
	if env := agentMCPEnv(); env != s.env {
		log.Info("🔌 The backend's env vars changed the MCP setup's environment, setting it up again")
		s.env = env
		s.client.UseAgentMCPGateway("")
		err = s.run()
	}
	if err != nil {
		return agentMCPSetup{}, fmt.Errorf("failed to fetch and store artifacts: %w", err)
	}
	return s.setup, nil
}

// startupStep runs one step of the start beside the others.
type startupStep struct {
	done chan struct{}
	err  error
}

func startStartupStep(run func() error) *startupStep {
	step := &startupStep{done: make(chan struct{})}
	go func() {
		defer close(step.done)
		step.err = run()
	}()
	return step
}

// wait returns the step's error once it is done, as often as it is called.
func (s *startupStep) wait() error {
	<-s.done
	return s.err
}

// agentMCPRetryDelays are the waits between attempts at the MCP key fetch or gateway probe.
var agentMCPRetryDelays = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}

// agentMCPRetrySleep is swapped out in tests.
var agentMCPRetrySleep = time.Sleep

// agentMCPSetup is how the agent CLI reaches remote MCP servers. The zero value keeps them in
// the agent's own config, as self-hosted agents did before the gateway.
type agentMCPSetup struct {
	nairi     *utils.NairiMCP // the Nairi agent MCP gateway entry
	stdioOnly bool            // managed agents keep only stdio servers, plus nairi on the gateway
	reprobe   bool            // a managed agent off the gateway, which may come back
}

// setupAgentMCP picks how the agent CLI reaches remote MCP servers. Only once it picks the
// gateway does the API client ask for MCP configs without the servers the gateway serves.
func setupAgentMCP(agentsApiClient *clients.AgentsApiClient, apiBaseURL, agentID string) agentMCPSetup {
	proxyURL := clients.AgentHTTPProxy()
	if proxyURL == "" && agentsApiClient.IsSelfHosted() {
		return setupSelfHostedAgentMCP(agentsApiClient, apiBaseURL, agentID)
	}
	// A managed agent with no AGENT_HTTP_PROXY, as in a Shard sandbox, probes directly: its
	// egress proxy fills in the key on the way out.
	key, err := managedMCPKey(agentsApiClient, proxyURL)
	if err == nil {
		// Stdio only too: a backend that fails to strip must not leave credentials on disk.
		return agentMCPSetup{nairi: useNairiMCP(agentsApiClient, apiBaseURL, agentID, key), stdioOnly: true}
	}
	if clients.AgentMCPStatus(err) == http.StatusForbidden {
		log.Error("🔌 The secret proxy filled in another agent's MCP key: it did not send this pod's id")
	}
	setup := failClosedAgentMCP(agentsApiClient, err)
	setup.reprobe = true
	return setup
}

var errManagedWithoutProxy = errors.New("managed agent without a secret proxy: AGENT_HTTP_PROXY is not set")

// failClosedAgentMCP keeps only the stdio servers of a managed agent off the gateway.
func failClosedAgentMCP(agentsApiClient *clients.AgentsApiClient, err error) agentMCPSetup {
	log.Error("🔌 Nairi agent MCP gateway unavailable, keeping only stdio MCP servers: %v", err)
	// Remote servers and their credentials come out of the MCP configs, as with the gateway.
	agentsApiClient.UseAgentMCPGateway(core.GetVersion())
	return agentMCPSetup{stdioOnly: true}
}

// setupSelfHostedAgentMCP uses the gateway when the backend has one, and otherwise keeps remote
// MCP servers in the agent's own config. A managed row with a self-hosted API key and no secret
// proxy gets a managed answer to the key fetch, and fails closed.
func setupSelfHostedAgentMCP(agentsApiClient *clients.AgentsApiClient, apiBaseURL, agentID string) agentMCPSetup {
	key, err := agentsApiClient.FetchMCPKey()
	if clients.IsManagedAgentMCPKey(key, err) {
		return failClosedAgentMCP(agentsApiClient, errManagedWithoutProxy)
	}
	if err != nil {
		log.Info("🔌 Nairi agent MCP gateway unavailable, keeping remote MCP servers local: %v", err)
		return agentMCPSetup{}
	}
	// Backends from before the gateway hand out keys too, so check it answers before giving up
	// the remote servers in the agent's own config.
	err = retryAgentMCP("Probing the Nairi agent MCP gateway", isRetryableAgentMCPError, func() error {
		return agentsApiClient.ProbeAgentMCPGateway(key, "")
	})
	if clients.IsAgentMCPRouteNotFound(err) {
		log.Info("🔌 No Nairi agent MCP gateway on this backend, keeping remote MCP servers local")
		return agentMCPSetup{}
	}
	if err != nil {
		log.Warn("🔌 Nairi agent MCP gateway unavailable, keeping remote MCP servers local: %v", err)
		return agentMCPSetup{}
	}
	return agentMCPSetup{nairi: useNairiMCP(agentsApiClient, apiBaseURL, agentID, key)}
}

// managedMCPKey fetches the placeholder the secret proxy fills, then pings the gateway through
// that proxy, as the agent CLI will: a proxy that does not send the pod's id fills in another
// agent's key, which the gateway refuses.
func managedMCPKey(agentsApiClient *clients.AgentsApiClient, proxyURL string) (string, error) {
	var key string
	err := retryAgentMCP("Fetching the MCP key", isRetryableAgentMCPError, func() error {
		var err error
		key, err = agentsApiClient.FetchMCPKey()
		return err
	})
	if err != nil {
		return "", err
	}
	// A 401 can be a secret proxy that does not have this agent's MCP key to fill in yet.
	isRetryableProbeError := func(err error) bool {
		return isRetryableAgentMCPError(err) || clients.AgentMCPStatus(err) == http.StatusUnauthorized
	}
	err = retryAgentMCP("Probing the Nairi agent MCP gateway through the secret proxy", isRetryableProbeError,
		func() error { return agentsApiClient.ProbeAgentMCPGateway(key, proxyURL) })
	if err != nil {
		return "", err
	}
	return key, nil
}

// isRetryableAgentMCPError is a network error, a 409 for an MCP key not ready yet, or a 5xx other
// than 501, the backend's answer when the gateway is turned off.
func isRetryableAgentMCPError(err error) bool {
	if errors.Is(err, clients.ErrAgentMCPUnreachable) {
		return true
	}
	status := clients.AgentMCPStatus(err)
	if status == http.StatusConflict {
		return true
	}
	return status >= http.StatusInternalServerError && status != http.StatusNotImplemented
}

// retryAgentMCP retries fn while retryable says so, so a backend blip does not cost the agent its
// gateway.
func retryAgentMCP(what string, retryable func(error) bool, fn func() error) error {
	for attempt := 0; ; attempt++ {
		err := fn()
		if err == nil || !retryable(err) || attempt == len(agentMCPRetryDelays) {
			return err
		}
		log.Info("🔌 %s failed, retrying in %s: %v", what, agentMCPRetryDelays[attempt], err)
		agentMCPRetrySleep(agentMCPRetryDelays[attempt])
	}
}

// useNairiMCP returns the gateway entry for the agent CLI and makes MCP config downloads leave
// out the servers the gateway serves.
func useNairiMCP(agentsApiClient *clients.AgentsApiClient, apiBaseURL, agentID, key string) *utils.NairiMCP {
	agentsApiClient.UseAgentMCPGateway(core.GetVersion())
	return nairiMCPEntry(apiBaseURL, agentID, key)
}

// nairiMCPEntry is the gateway entry for the agent CLI.
func nairiMCPEntry(apiBaseURL, agentID, key string) *utils.NairiMCP {
	headers := map[string]string{"Authorization": "Bearer " + key}
	if agentID != "" {
		headers["X-AGENT-ID"] = agentID
	}
	log.Info("🔌 Using the Nairi agent MCP gateway at %s%s", apiBaseURL, clients.NairiAgentMCPGatewayPath)
	return &utils.NairiMCP{URL: apiBaseURL + clients.NairiAgentMCPGatewayPath, Headers: headers}
}

// agentMCPReprobeInterval is how often a managed agent off the gateway tries it again; swapped out
// in tests.
var agentMCPReprobeInterval = 5 * time.Minute

// agentMCPConfig holds the agent CLI's MCP setup and writes it. Writes hold mu, so a re-probe
// never races another write or writes back a setup that is no longer current.
type agentMCPConfig struct {
	mu        sync.Mutex
	refreshMu sync.Mutex // one refresh or gateway move at a time; they set up and download outside mu
	setup     agentMCPSetup
	// Replaced under refreshMu and mu, never changed: the message handler shares the start's client.
	client        *clients.AgentsApiClient
	apiBaseURL    string
	agentID       string
	agentType     string
	workDir       string
	targetHomeDir string
}

func (c *agentMCPConfig) current() agentMCPSetup {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.setup
}

// slackServer is the Slack MCP server next to the gateway. Without the gateway there is no key for it.
func (c *agentMCPConfig) slackServer(offer models.SlackToolsOffer) *clients.SlackMCP {
	c.mu.Lock()
	defer c.mu.Unlock()
	nairi := c.setup.nairi
	if nairi == nil {
		return nil
	}
	name := offer.ServerName
	for utils.MentionsMCPServer(c.agentType, c.targetHomeDir, c.workDir, name) {
		name += "-2"
	}
	headers := maps.Clone(nairi.Headers)
	authorization := headers["Authorization"]
	delete(headers, "Authorization")
	return &clients.SlackMCP{Name: name, URL: nairi.URL + "/slack", Authorization: authorization, Headers: headers}
}

// writeMCPConfigs writes the downloaded MCP configs and the setup into the agent CLI's config.
func (c *agentMCPConfig) writeMCPConfigs() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := processMCPConfigs(c.agentType, c.workDir, c.targetHomeDir, c.setup); err != nil {
		return fmt.Errorf("failed to process MCP configs: %w", err)
	}
	return nil
}

// claudeAllowRules returns an allow rule per MCP server in the agent CLI's config. Under mu, so a
// launch never reads the MCP directory while a download is written to it.
func (c *agentMCPConfig) claudeAllowRules() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	rules, err := utils.ClaudeMCPAllowRules(c.setup.nairi, c.setup.stdioOnly)
	if err != nil {
		log.Warn("🔌 Failed to list MCP servers for Claude allow rules: %v", err)
		return nil
	}
	return rules
}

// reprobeGateway tries the gateway again every agentMCPReprobeInterval until ctx ends. Without it,
// a backend blip, a host reboot or a stale secret proxy at startup kept a managed agent off the
// gateway until a restart. Once on it, each tick checks the CLI did not drop the gateway entry.
func (c *agentMCPConfig) reprobeGateway(ctx context.Context) {
	if !c.current().reprobe {
		return
	}
	ticker := time.NewTicker(agentMCPReprobeInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if c.current().nairi != nil {
			c.restoreGatewayEntry()
			continue
		}
		c.moveToGateway()
	}
}

// moveToGateway rewrites the agent CLI's MCP config with the gateway entry if the gateway answers.
// Running jobs keep their CLI; new ones read the new config.
func (c *agentMCPConfig) moveToGateway() {
	// Under refreshMu, so a refresh downloading outside mu never stores its download for the old setup.
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	key, err := managedMCPKey(c.client, clients.AgentHTTPProxy())
	if err != nil {
		return
	}
	// Failing closed already made the API client ask for MCP configs without remote servers.
	gateway := agentMCPSetup{nairi: nairiMCPEntry(c.apiBaseURL, c.agentID, key), stdioOnly: true}
	// Outside mu, so the download's retries never hold up a turn's launch.
	download, err := downloadArtifacts(c.client, gateway)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		err = download.store()
	}
	if err == nil {
		err = processMCPConfigs(c.agentType, c.workDir, c.targetHomeDir, gateway)
	}
	if err != nil {
		log.Warn("🔌 Failed to move the agent to the Nairi agent MCP gateway, retrying later: %v", err)
		return
	}
	c.setup = gateway
	log.Info("🔌 Nairi agent MCP gateway reachable again, moved the agent to it")
}

// restoreGatewayEntry writes the agent CLI's MCP config again if it lost the gateway entry: a CLI
// running during the move can write its own copy of the config back over it.
func (c *agentMCPConfig) restoreGatewayEntry() {
	c.mu.Lock()
	defer c.mu.Unlock()
	present, err := utils.HasNairiMCPEntry(c.agentType, c.targetHomeDir, c.setup.nairi.URL)
	if err != nil {
		log.Warn("🔌 Failed to check the agent's MCP config for the Nairi agent MCP gateway: %v", err)
		return
	}
	if present {
		return
	}
	if err := processMCPConfigs(c.agentType, c.workDir, c.targetHomeDir, c.setup); err != nil {
		log.Warn("🔌 Failed to restore the Nairi agent MCP gateway entry, retrying later: %v", err)
		return
	}
	log.Info("🔌 Restored the Nairi agent MCP gateway entry the agent CLI dropped")
}

// refresh downloads the agent's artifacts again and rewrites the agent CLI's rules, MCP config
// and skills, so a config change in Nairi needs no nairid restart. Running jobs keep their CLI;
// new ones read the new config.
func (c *agentMCPConfig) refresh() error {
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	// A self-hosted agent's first boot can beat its registration, get a 400 from the mcp-key route
	// and stay off the gateway. Try it again before the download, which depends on the answer. On a
	// copy of the client, published only with the setup it was made for.
	client := c.client.Copy()
	setup := c.current()
	if setup == (agentMCPSetup{}) {
		setup = setupAgentMCP(client, c.apiBaseURL, c.agentID)
	}

	// Outside mu, so the download's retries never hold up a turn's launch. refreshMu keeps the setup
	// as it is until the download is stored; a failed one leaves the artifact folders as they were.
	download, err := downloadArtifacts(client, setup)
	if err != nil {
		return fmt.Errorf("failed to fetch and store artifacts: %w", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := download.store(); err != nil {
		return fmt.Errorf("failed to fetch and store artifacts: %w", err)
	}
	if err := processAgentRules(c.agentType, c.workDir, c.targetHomeDir); err != nil {
		return fmt.Errorf("failed to process agent rules: %w", err)
	}
	if err := processMCPConfigs(c.agentType, c.workDir, c.targetHomeDir, setup); err != nil {
		return fmt.Errorf("failed to process MCP configs: %w", err)
	}
	// Only now, so a launch never allows a server the agent CLI's config doesn't have yet.
	c.setup = setup
	c.client = client
	if err := processSkills(c.agentType, c.targetHomeDir); err != nil {
		return fmt.Errorf("failed to process skills: %w", err)
	}
	// The OpenCode rules step deletes opencode.json, permissions included, as startup does.
	if err := processPermissions(c.agentType, c.workDir, c.targetHomeDir); err != nil {
		return fmt.Errorf("failed to process permissions: %w", err)
	}
	return nil
}

// processAgentRules processes rules from nairid's config directory based on agent type
// targetHomeDir specifies the home directory to deploy rules to.
// If empty, uses the current user's home directory.
func processAgentRules(agentType, workDir, targetHomeDir string) error {
	log.Info("📋 Processing agent rules for agent type: %s", agentType)

	var processor utils.RulesProcessor

	switch agentType {
	case "claude":
		processor = utils.NewClaudeCodeRulesProcessor(workDir)
	case "opencode":
		processor = utils.NewOpenCodeRulesProcessor(workDir)
	case "codex":
		processor = utils.NewCodexRulesProcessor()
	default:
		return fmt.Errorf("unknown agent type: %s", agentType)
	}

	if err := processor.ProcessRules(targetHomeDir); err != nil {
		return fmt.Errorf("failed to process rules: %w", err)
	}

	return nil
}

// processMCPConfigs processes MCP configs from nairid's config directory based on agent type
// targetHomeDir specifies the home directory to deploy configs to.
// If empty, uses the current user's home directory.
func processMCPConfigs(agentType, workDir, targetHomeDir string, mcpSetup agentMCPSetup) error {
	log.Info("🔌 Processing MCP configs for agent type: %s", agentType)

	processor, err := newMCPProcessor(agentType, workDir, mcpSetup)
	if err != nil {
		return err
	}

	if err := processor.ProcessMCPConfigs(targetHomeDir); err != nil {
		return fmt.Errorf("failed to process MCP configs: %w", err)
	}

	return nil
}

// newMCPProcessor picks the processor that writes mcpSetup into the agent CLI's config.
func newMCPProcessor(agentType, workDir string, mcpSetup agentMCPSetup) (utils.MCPProcessor, error) {
	if mcpSetup.stdioOnly {
		return utils.NewStdioOnlyMCPProcessor(agentType, mcpSetup.nairi)
	}

	switch agentType {
	case "claude":
		return utils.NewClaudeCodeMCPProcessor(workDir, mcpSetup.nairi), nil
	case "opencode":
		return utils.NewOpenCodeMCPProcessor(workDir, mcpSetup.nairi), nil
	case "codex":
		return utils.NewCodexMCPProcessor(mcpSetup.nairi), nil
	}
	return nil, fmt.Errorf("unknown agent type: %s", agentType)
}

// processSkills processes skills from nairid's config directory based on agent type
// targetHomeDir specifies the home directory to deploy skills to.
// If empty, uses the current user's home directory.
func processSkills(agentType, targetHomeDir string) error {
	log.Info("🎯 Processing skills for agent type: %s", agentType)

	var processor utils.SkillsProcessor

	switch agentType {
	case "claude":
		processor = utils.NewClaudeCodeSkillsProcessor()
	case "opencode":
		processor = utils.NewOpenCodeSkillsProcessor()
	case "codex":
		processor = utils.NewCodexSkillsProcessor()
	default:
		return fmt.Errorf("unknown agent type: %s", agentType)
	}

	if err := processor.ProcessSkills(targetHomeDir); err != nil {
		return fmt.Errorf("failed to process skills: %w", err)
	}

	return nil
}

// processPermissions configures agent-specific permissions for automated operation
// targetHomeDir specifies the home directory to deploy config to.
// If empty, uses the current user's home directory.
func processPermissions(agentType, workDir, targetHomeDir string) error {
	log.Info("🔓 Processing permissions for agent type: %s", agentType)

	var processor utils.PermissionsProcessor

	switch agentType {
	case "opencode":
		// OpenCode requires explicit permission configuration for yolo mode
		processor = utils.NewOpenCodePermissionsProcessor(workDir)
	case "claude", "codex":
		// Claude and Codex handle permissions via CLI flags
		processor = utils.NewNoOpPermissionsProcessor()
	default:
		return fmt.Errorf("unknown agent type: %s", agentType)
	}

	if err := processor.ProcessPermissions(targetHomeDir); err != nil {
		return fmt.Errorf("failed to process permissions: %w", err)
	}

	return nil
}

// resolveRepositoryContext determines the repository mode and path based on the --repo flag
// and current working directory. Returns a RepositoryContext indicating:
// - Repo mode with explicit path (--repo flag provided)
// - Repo mode with auto-detected path (cwd is a git root)
// - No-repo mode (cwd is not a git repository)
func resolveRepositoryContext(repoPath string, gitClient *clients.GitClient) (*models.RepositoryContext, error) {
	var repoContext *models.RepositoryContext
	var err error
	if repoPath != "" {
		repoContext, err = resolveExplicitRepoPath(repoPath)
	} else {
		repoContext, err = resolveAutoDetectedRepoContext(gitClient)
	}
	if err != nil {
		return nil, err
	}
	// A hosted agent with no repo starts in a folder its tool can git init, so there only --repo counts.
	clients.SetRepoMode(repoContext.IsRepoMode && (repoPath != "" || clients.AgentExecUser() == ""))
	return repoContext, nil
}

func resolveExplicitRepoPath(repoPath string) (*models.RepositoryContext, error) {
	absRepoPath, err := absoluteRepoPath(repoPath)
	if err != nil {
		return nil, err
	}

	if _, err := os.Stat(absRepoPath); os.IsNotExist(err) {
		return nil, fmt.Errorf("repository path does not exist: %s", absRepoPath)
	}

	log.Info("📦 Repository mode enabled (explicit): %s", absRepoPath)
	return &models.RepositoryContext{
		RepoPath:   absRepoPath,
		IsRepoMode: true,
	}, nil
}

func resolveAutoDetectedRepoContext(gitClient *clients.GitClient) (*models.RepositoryContext, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("failed to get current working directory: %w", err)
	}

	if gitClient.IsGitRepositoryRoot() == nil {
		log.Info("📦 Repository mode enabled (auto-detected): %s", cwd)
		return &models.RepositoryContext{
			RepoPath:   cwd,
			IsRepoMode: true,
		}, nil
	}

	log.Info("📦 No-repo mode enabled - not in a git repository")
	return &models.RepositoryContext{
		IsRepoMode: false,
	}, nil
}

// agentReposTryTimeout bounds each try at the repo list, which runs at every start of a hosted agent.
var agentReposTryTimeout = 10 * time.Second

// agentReposRetryDelays are the waits between the three tries at the repo list.
var agentReposRetryDelays = []time.Duration{time.Second, 2 * time.Second}

// agentReposRetrySleep is swapped out in tests.
var agentReposRetrySleep = time.Sleep

// resolveAgentRepos asks the backend for the repos of a hosted agent started with one --repo, whose
// identifier is startRepo. It returns them with the start repo first, or nil while the agent keeps only the
// repo it was started with: without a hosted agent's key, with an older backend, after three failed tries,
// or when the list does not add to the start repo. It never fails, so the agent always starts.
func resolveAgentRepos(agentsApiClient *clients.AgentsApiClient, repoPath, startRepo string) []usecases.RepoName {
	if repoPath == "" || !agentsApiClient.HasHostedKey() {
		return nil
	}
	start, err := usecases.ParseRepoName(startRepo)
	if err != nil {
		log.Info("📦 Not asking the backend for this agent's repos, it keeps the one it was started with: %v", err)
		return nil
	}

	log.Info("📦 Asking the backend for this agent's repos")
	listed, err := fetchAgentRepos(agentsApiClient)
	if errors.Is(err, clients.ErrAgentReposNotFound) {
		log.Info("📦 The backend has no repo list, an older version: this agent keeps its one repo, %s", start)
		return nil
	}
	if err != nil {
		log.Warn("📦 Failed to get this agent's repos from the backend in %d tries, it keeps its one repo, %s: %v",
			len(agentReposRetryDelays)+1, start, err)
		return nil
	}

	repos, err := addedAgentRepos(start, listed)
	if err != nil {
		log.Info("📦 This agent keeps its one repo, %s: %v", start, err)
		return nil
	}
	names := make([]string, 0, len(repos))
	for _, repo := range repos {
		names = append(names, repo.String())
	}
	log.Info("📦 The backend lists %d repos for this agent: %s", len(repos), strings.Join(names, ", "))
	return repos
}

// fetchAgentRepos tries three times. An older backend's 404 is not tried again.
func fetchAgentRepos(agentsApiClient *clients.AgentsApiClient) ([]string, error) {
	for try := 0; ; try++ {
		ctx, cancel := context.WithTimeout(context.Background(), agentReposTryTimeout)
		repos, err := agentsApiClient.FetchAgentRepos(ctx)
		cancel()
		if err == nil || errors.Is(err, clients.ErrAgentReposNotFound) || try == len(agentReposRetryDelays) {
			return repos, err
		}
		log.Info("📦 Asking the backend for this agent's repos failed, retrying in %s: %v", agentReposRetryDelays[try], err)
		agentReposRetrySleep(agentReposRetryDelays[try])
	}
}

// addedAgentRepos is the start repo followed by the other repos the backend lists, when the list holds the
// start repo and adds to it. Otherwise its error says why the agent keeps only the start repo, and names a
// refused repo only by its place in the list.
func addedAgentRepos(start usecases.RepoName, listed []string) ([]usecases.RepoName, error) {
	if len(listed) == 0 {
		return nil, errors.New("the backend lists no repos")
	}
	names, err := usecases.ParseAgentRepos(listed)
	if err != nil {
		return nil, fmt.Errorf("the backend's list is refused: %w", err)
	}
	repos := []usecases.RepoName{start}
	startListed := false
	for i, name := range names {
		if !strings.EqualFold(name.Owner(), start.Owner()) {
			return nil, fmt.Errorf("the backend's list is refused: its repo number %d has another owner", i+1)
		}
		if !startListed && strings.EqualFold(name.String(), start.String()) {
			startListed = true
			continue
		}
		repos = append(repos, name)
	}
	switch {
	case !startListed:
		return nil, errors.New("the backend's list does not hold it")
	case len(repos) == 1:
		return nil, errors.New("the backend lists only this one")
	}
	if err := usecases.CheckAgentRepos(repos); err != nil {
		return nil, fmt.Errorf("the backend's list with this repo first is refused: %w", err)
	}
	return repos, nil
}

// startExtraRepoClones has a hosted agent with two or more repos clone repos 2 to 5 in the background, now and
// at each new job while one is missing. An agent with one repo gets nothing, and so does nairid on a customer's
// own machine, whatever repos it is given: its key says so.
func startExtraRepoClones(
	agentsApiClient *clients.AgentsApiClient, setOnNewJob func(func()), homeClone string, agentRepos []usecases.RepoName,
) *usecases.ExtraRepoClones {
	if !agentsApiClient.HasHostedKey() {
		return nil
	}
	extraClones := usecases.NewExtraRepoClones(homeClone, agentRepos)
	if extraClones == nil {
		return nil
	}
	setOnNewJob(extraClones.TryInBackground)
	extraClones.TryInBackground()
	return extraClones
}

// startJobFolders gives every new job of an agent whose other repos nairid clones a job folder.
func startJobFolders(
	gitUseCase *usecases.GitUseCase, messageHandler *handlers.MessageHandler, homeClone string, extraClones *usecases.ExtraRepoClones,
) *usecases.AgentJobFolders {
	if extraClones == nil {
		return nil
	}
	jobFolders := gitUseCase.NewAgentJobFolders(extraClones.AgentRepos(homeClone), extraClones.State)
	messageHandler.SetJobFolders(jobFolders)
	return jobFolders
}

// inSecureMode says whether the agent cannot push or open PRs by itself: Claude Code asks before each
// command and Codex runs in a sandbox without network unless the permissions are bypassed. OpenCode
// only runs with the permissions bypassed.
func inSecureMode(permissionMode string) bool {
	return permissionMode != "bypassPermissions"
}

func NewCmdRunner(agentType, permissionMode, model string, repoFlags []string) (*CmdRunner, error) {
	log.Info("📋 Starting to initialize CmdRunner with agent: %s", agentType)
	initStarted := time.Now()
	repoPath := homeRepoFlag(repoFlags)

	// Validate model compatibility with agent
	if err := validateModelForAgent(agentType, model); err != nil {
		return nil, err
	}

	configDir, err := env.GetConfigDir()
	if err != nil {
		return nil, fmt.Errorf("failed to get config directory: %w", err)
	}

	// Initialize environment manager first
	envManager, err := env.NewEnvManager()
	if err != nil {
		return nil, fmt.Errorf("failed to create environment manager: %w", err)
	}

	// Start periodic refresh every 1 minute
	envManager.StartPeriodicRefresh(1 * time.Minute)

	// Get API key and WS URL for agents API client
	// Support legacy EKSEC_* env vars for backwards compatibility
	nairiAPIKey := envManager.Get("NAIRI_API_KEY")
	if nairiAPIKey == "" {
		nairiAPIKey = envManager.Get("EKSEC_API_KEY") // Legacy env var
	}
	if nairiAPIKey == "" {
		return nil, fmt.Errorf("NAIRI_API_KEY environment variable is required but not set")
	}

	wsURL := envManager.Get("NAIRI_WS_API_URL")
	if wsURL == "" {
		wsURL = envManager.Get("EKSEC_WS_API_URL") // Legacy env var
	}
	if wsURL == "" {
		wsURL = "https://api.nairi.ai/socketio/"
	}

	// Extract base URL for API client (remove /socketio/ suffix)
	apiBaseURL := strings.TrimSuffix(wsURL, "/socketio/")
	// Get agent ID for X-AGENT-ID header (used to disambiguate containers sharing API keys)
	agentIDForAPI := envManager.Get("NAIRI_AGENT_ID")
	if agentIDForAPI == "" {
		agentIDForAPI = envManager.Get("EKSEC_AGENT_ID") // Legacy env var
	}
	agentsApiClient := clients.NewAgentsApiClient(nairiAPIKey, apiBaseURL, agentIDForAPI)
	log.Info("🔗 Configured agents API client with base URL: %s", apiBaseURL)

	repoFolders, err := checkRepoFolders(repoFlags, agentsApiClient.HasHostedKey())
	if err != nil {
		return nil, err
	}

	// The MCP setup and the artifact download ask the backend for other things than the env vars, so
	// they run beside them.
	mcpStart := startAgentMCPAndArtifacts(agentsApiClient, apiBaseURL, agentIDForAPI)
	// A start that fails leaves no download writing.
	defer func() { _ = mcpStart.step.wait() }()

	envStarted := time.Now()
	// Fetch and set Anthropic token BEFORE initializing anything else
	if err := fetchAndSetToken(agentsApiClient, envManager); err != nil {
		return nil, fmt.Errorf("failed to fetch and set token: %w", err)
	}

	// Fetch and apply environment variables (self-hosted only)
	if err := fetchAndApplyEnvVars(agentsApiClient, envManager); err != nil {
		return nil, fmt.Errorf("failed to fetch and apply env vars: %w", err)
	}
	envTook := time.Since(envStarted)

	// After the .env file and the backend's variables are in, so NAIRI_LOG_FILES set in either counts.
	logDir := sessionLogDir(configDir)

	// Get current working directory for Codex client
	workDir, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("failed to get working directory: %w", err)
	}

	// Determine target home directory for artifact deployment.
	// When AGENT_EXEC_USER is set (managed container mode), artifacts should be
	// deployed to that user's home directory since the agent process runs as that user.
	// This ensures skills, rules, and MCP configs are accessible to the agent.
	targetHomeDir := ""
	if execUser := clients.AgentExecUser(); execUser != "" {
		targetHomeDir = "/home/" + execUser
		log.Info("🏠 Agent exec user configured: %s, deploying artifacts to %s", execUser, targetHomeDir)
	}

	memoryInstance := agentIDForAPI
	if memoryInstance == "" {
		memoryInstance = workDir // one nairid runs per folder
	}
	memorySyncer, err := memory.New(agentsApiClient, configDir, memoryInstance, agentType, targetHomeDir)
	if err != nil {
		return nil, fmt.Errorf("failed to set up agent memory: %w", err)
	}
	// Beside the other requests, and before the rules step, which keeps the Memory section.
	memorySync := startStartupStep(func() error {
		ctx, cancel := context.WithTimeout(context.Background(), memory.BeforeWorkTimeout)
		defer cancel()
		memorySyncer.Sync(ctx, nil)
		return nil
	})
	defer func() { _ = memorySync.wait() }()

	gitClient := clients.NewGitClient()

	// Handle repository path and create repository context.
	// This must happen before namespace resolution so we can derive the repo identifier.
	repoContext, err := resolveRepositoryContext(repoPath, gitClient)
	if err != nil {
		return nil, err
	}

	// If in repo mode, configure gitClient so we can fetch the repo identifier for namespacing
	if repoContext.IsRepoMode {
		gitClient.SetRepoPathProvider(func() string {
			return repoContext.RepoPath
		})
	}

	// Resolve per-instance namespace for path isolation.
	// Prevents multiple nairid instances from corrupting each other's worktrees and state.
	// See: https://github.com/nairiai/nairid/issues/201
	var repoIdentifier string
	if repoContext.IsRepoMode {
		repoIdentifier, _ = gitClient.GetRepositoryIdentifier()
	}
	var agentRepos []usecases.RepoName
	var reposTook time.Duration
	backendRepos := startStartupStep(func() error {
		started := time.Now()
		agentRepos = resolveAgentRepos(agentsApiClient, repoPath, repoIdentifier)
		reposTook = time.Since(started)
		return nil
	})
	defer func() { _ = backendRepos.wait() }()

	mcpSetup, err := mcpStart.wait()
	if err != nil {
		return nil, err
	}

	mcpConfig := &agentMCPConfig{
		setup:  mcpSetup,
		client: agentsApiClient, apiBaseURL: apiBaseURL, agentID: agentIDForAPI,
		agentType: agentType, workDir: workDir, targetHomeDir: targetHomeDir,
	}

	_ = memorySync.wait()

	// Process rules based on agent type
	if err := processAgentRules(agentType, workDir, targetHomeDir); err != nil {
		return nil, fmt.Errorf("failed to process agent rules: %w", err)
	}

	// After the rules: OpenCode's removes an opencode.json left from before.
	if err := mcpConfig.writeMCPConfigs(); err != nil {
		return nil, err
	}

	// Process skills based on agent type
	if err := processSkills(agentType, targetHomeDir); err != nil {
		return nil, fmt.Errorf("failed to process skills: %w", err)
	}

	// Process permissions based on agent type (enables yolo mode for OpenCode)
	if err := processPermissions(agentType, workDir, targetHomeDir); err != nil {
		return nil, fmt.Errorf("failed to process permissions: %w", err)
	}

	// Create the appropriate CLI agent service (now with all dependencies available)
	cliAgent, err := createCLIAgent(
		agentType, permissionMode, model, logDir, workDir, agentsApiClient, envManager, mcpConfig.claudeAllowRules,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create CLI agent: %w", err)
	}

	err = cliAgent.CleanupOldLogs(log.FileRetentionDays)
	if err != nil {
		log.Error("Warning: Failed to cleanup old session logs: %v", err)
		// Don't exit - this is not critical for agent operation
	}

	_ = backendRepos.wait()
	if repoFolders != nil {
		agentRepos = repoFolderNames(repoFolders)
	}
	instanceNamespace, err := env.ResolveInstanceNamespace(envManager, repoIdentifier)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve instance namespace: %w", err)
	}
	log.Info("🔒 Instance namespace: %s", instanceNamespace)

	// Set up namespaced per-instance directories and state path
	instanceDir, err := env.NamespacedInstanceDir(configDir, instanceNamespace)
	if err != nil {
		return nil, err
	}
	statePath := env.NamespacedStatePath(instanceDir)
	configDirs, err := env.AllConfigDirs(configDir)
	if err != nil {
		log.Warn("⚠️ Other users may be able to read state files in an older config folder: %v", err)
	}
	for _, dir := range configDirs {
		models.RestrictStateFiles(dir)
	}

	// Restore app state from persisted data
	appState, agentID, err := handlers.RestoreAppState(statePath)
	if err != nil {
		return nil, fmt.Errorf("failed to restore app state: %w", err)
	}

	// Set repository context in app state
	appState.SetRepositoryContext(repoContext)

	// Re-configure gitClient to use repository path from app state (dynamic provider)
	gitClient.SetRepoPathProvider(func() string {
		ctx := appState.GetRepositoryContext()
		return ctx.RepoPath
	})

	// Initialize ConnectionState and MessageSender
	connectionState := handlers.NewConnectionState()
	messageSender := handlers.NewMessageSender(connectionState, agentsApiClient)
	messageSender.SetOutbox(appState)
	messageSender.SetUnsentFiles(utils.NewUnsentFiles(filepath.Join(instanceDir, "unsent-files"), agentsApiClient))

	gitUseCase := usecases.NewGitUseCase(gitClient, appState)
	gitUseCase.SetNamespace(instanceNamespace)

	messageHandler := handlers.NewMessageHandler(cliAgent, gitUseCase, appState, envManager, messageSender, agentsApiClient)
	messageHandler.SetSecureMode(inSecureMode(permissionMode))
	messageHandler.SetMemorySync(memorySyncer.Sync)
	messageHandler.SetSlackServer(mcpConfig.slackServer)

	// Create the CmdRunner instance
	cr := &CmdRunner{
		messageHandler:    messageHandler,
		messageSender:     messageSender,
		connectionState:   connectionState,
		gitUseCase:        gitUseCase,
		cliAgent:          cliAgent,
		appState:          appState,
		envManager:        envManager,
		agentID:           agentID,
		agentsApiClient:   agentsApiClient,
		mcpConfig:         mcpConfig,
		memorySyncer:      memorySyncer,
		agentRepos:        agentRepos,
		repoFolders:       repoFolders,
		wsURL:             wsURL,
		nairiAPIKey:       nairiAPIKey,
		instanceNamespace: instanceNamespace,
		woke:              make(chan struct{}, 1),
	}
	cr.startup.env = envTook
	cr.startup.mcp, cr.startup.artifacts = mcpStart.mcpTook, mcpStart.artifactsTook
	cr.startup.artifactsCached, cr.startup.artifactsKept = mcpStart.artifactsCached, mcpStart.artifactsKept
	cr.startup.repos = reposTook

	// Initialize dual worker pools that persist for the app lifetime
	// MAX_CONCURRENCY controls how many concurrent jobs can be processed
	// Default is 1 (sequential processing) for backward compatibility
	maxConcurrency := gitUseCase.GetMaxConcurrency()
	if maxConcurrency > 1 {
		log.Info("🔧 MAX_CONCURRENCY set to %d (concurrent job processing enabled)", maxConcurrency)
	}
	cr.blockingWorkerPool = workerpool.New(maxConcurrency) // concurrent conversation processing
	cr.instantWorkerPool = workerpool.New(5)               // parallel PR status checks

	// Initialize job dispatcher for per-job message sequencing
	cr.dispatcher = handlers.NewJobDispatcher(
		cr.messageHandler,
		cr.blockingWorkerPool,
		cr.appState,
	)
	log.Info("🔀 Initialized job dispatcher for per-job message sequencing")

	// Initialize message poller for HTTP redundancy (polls every 30s and right after each connect)
	cr.messagePoller = handlers.NewMessagePoller(
		cr.agentsApiClient,
		cr.dispatcher,
		cr.messageHandler,
		cr.appState,
		30*time.Second,
	)

	// Wire up the job evictor so MessageHandler can signal dispatcher to stop failed jobs
	cr.messageHandler.SetJobEvictor(cr.dispatcher)

	cr.idleReporter = handlers.NewIdleReporter(handlers.IdleSources{
		RunningTurns:   messageHandler.RunningTurns,
		QueuedMessages: cr.dispatcher.PendingMessages,
		Outbox:         appState.OutboxCount,
	})
	cr.dispatcher.SetIdleReporter(cr.idleReporter)
	messageHandler.SetIdleReporter(cr.idleReporter)
	messageSender.SetIdleReporter(cr.idleReporter)
	cr.idleReporter.Start(context.Background())

	// Initialize worktree pool if concurrency enabled and in repo mode
	// Note: repoContext is already set above, we just refresh it here
	var worktreePool *usecases.WorktreePool
	reclaimedFull := false
	repoContext = appState.GetRepositoryContext()
	if gitUseCase.ShouldUseWorktrees() && repoContext.IsRepoMode {
		// Get pool size from environment, default to MAX_CONCURRENCY
		poolSize := maxConcurrency
		if envVal := envManager.Get("WORKTREE_POOL_SIZE"); envVal != "" {
			if val, err := strconv.Atoi(envVal); err == nil && val > 0 {
				poolSize = val
			}
		}

		worktreeBasePath, err := gitUseCase.GetWorktreeBasePath()
		if err != nil {
			return nil, fmt.Errorf("failed to get worktree base path: %w", err)
		}
		// Older versions made it 0755, and the cleanup below removes worktrees as the agent user.
		if err := clients.EnsureWorktreeBaseDir(worktreeBasePath); err != nil {
			log.Warn("⚠️ Failed to prepare worktree base directory: %v", err)
		}
		if basePaths, err := gitUseCase.WorktreeBasePaths(); err == nil && len(basePaths) > 1 {
			if err := clients.EnsureWorktreeBaseDir(basePaths[1]); err != nil {
				log.Warn("⚠️ Failed to prepare the worktree directory under its other name: %v", err)
			}
		}

		worktreePool = usecases.NewWorktreePool(
			gitUseCase.GetGitClient(),
			worktreeBasePath,
			poolSize,
		)
		gitUseCase.SetWorktreePool(worktreePool)

		// Create context for pool lifecycle
		cr.poolCtx, cr.poolCancel = context.WithCancel(context.Background())

		// Apply the latest GitHub token before the pool talks to the remote, so it doesn't use a
		// stale token from the remote URL or rewrite .git/config while worktrees are being added.
		gitUseCase.GithubTokenUpdateHook()

		// Clean up stale job worktrees with broken git references
		// This can happen when containers are recreated - old job worktrees remain
		// but their git links point to non-existent directories
		if err := gitUseCase.CleanupStaleJobWorktrees(); err != nil {
			log.Warn("⚠️ Failed to clean up stale job worktrees: %v", err)
		}

		// Reclaim any orphaned pool worktrees from previous crash
		if err := worktreePool.ReclaimOrphanedPoolWorktrees(); err != nil {
			log.Warn("⚠️ Failed to reclaim orphaned pool worktrees: %v", err)
		}

		// Start the pool replenisher
		reclaimedFull = worktreePool.Start(cr.poolCtx)
		log.Info("🏊 Worktree pool initialized (target size: %d)", poolSize)
	}

	// Register GitHub token update hook
	envManager.RegisterReloadHook(gitUseCase.GithubTokenUpdateHook)
	log.Info("📎 Registered GitHub token update hook")

	// Wait for the pool's first worktree before recovering jobs. This prevents the pool's
	// resetMainRepoToDefaultBranch() (git reset --hard) from racing job recovery's
	// SwitchToJobBranch() for .git/index.lock; the rest of the fill only runs git worktree add.
	// Worktrees reclaimed from disk that fill the pool need no reset, only a refresh that jobs wait for.
	if reclaimedFull {
		log.Info("🏊 Worktree pool: worktrees from the last run fill it, starting without waiting for their refresh")
	}
	if worktreePool != nil && !reclaimedFull {
		poolStarted := time.Now()
		worktreePool.WaitForInitialFill()
		cr.startup.pool = time.Since(poolStarted)
	}

	extraClones := startExtraRepoClones(agentsApiClient, messageHandler.SetOnNewJob, repoContext.RepoPath, agentRepos)
	cr.jobFolders = startJobFolders(gitUseCase, messageHandler, repoContext.RepoPath, extraClones)
	if repoFolders != nil {
		cr.jobFolders = startJobFoldersInRepoFolders(gitUseCase, messageHandler.SetJobFolders, repoFolders)
	}

	cr.recoverJobs(false)

	// Started last: they download the artifacts again, which the rules and skills above read.
	go mcpConfig.reprobeGateway(context.Background())
	if mcpStart.artifactsKept {
		go mcpConfig.retryKeptArtifacts(context.Background(), mcpStart.artifactsRetryAt)
	}

	cr.startup.init = time.Since(initStarted)
	log.Info("📋 Completed successfully - initialized CmdRunner with %s agent", agentType)
	return cr, nil
}

// recoverJobsAtStart is handlers.RecoverJobs. Tests stand in for it.
var recoverJobsAtStart = handlers.RecoverJobs

// recoverJobs recovers in-progress jobs and queued messages on program startup (NOT on Socket.io reconnect)
// This enables crash recovery - we only want to recover jobs once when the program starts. A recovered job can
// write into its repo folders, so a start with two or more --repo recovers only once main has locked and checked
// every folder; checked says whether it has.
func (cr *CmdRunner) recoverJobs(checked bool) {
	if checked != (cr.repoFolders != nil) {
		return
	}
	recoverJobsAtStart(cr.appState, cr.gitUseCase, cr.dispatcher, cr.messageHandler)
}

// createCLIAgent creates the appropriate CLI agent based on the agent type
func createCLIAgent(
	agentType, permissionMode, model, logDir, workDir string,
	agentsApiClient *clients.AgentsApiClient,
	envManager *env.EnvManager,
	claudeAllowedTools func() []string,
) (services.CLIAgent, error) {
	// Apply default models when not specified
	if model == "" {
		switch agentType {
		case "codex":
			model = "gpt-6.1-sol"
		case "opencode":
			model = "opencode/claude-sonnet-5-5"
			// claude uses an empty string for its default
		}
	}

	switch agentType {
	case "claude":
		claudeClient := claudeclient.NewClaudeClient(permissionMode, claudeAllowedTools)
		return claudeservice.NewClaudeService(claudeClient, logDir, model, agentsApiClient, envManager), nil
	case "codex":
		codexClient := codexclient.NewCodexClient(permissionMode, workDir)
		return codexservice.NewCodexService(codexClient, logDir, model), nil
	case "opencode":
		opencodeClient := opencodeclient.NewOpenCodeClient()
		return opencodeservice.NewOpenCodeService(opencodeClient, logDir, model), nil
	default:
		return nil, fmt.Errorf("unsupported agent type: %s", agentType)
	}
}

type Options struct {
	//nolint
	Agent             string   `long:"agent" description:"CLI agent to use (claude, codex, or opencode)" choice:"claude" choice:"codex" choice:"opencode" default:"claude"`
	BypassPermissions bool     `long:"claude-bypass-permissions" description:"Run the coding agent without permission checks. Works with every --agent and is required for opencode (WARNING: Only use in controlled sandbox environments)"`
	Model             string   `long:"model" description:"Model to use (agent-specific: claude: sonnet/haiku/opus or full model name, codex: any model string, opencode: provider/model format)"`
	Repo              []string `long:"repo" description:"Path to git repository (absolute or relative). If not provided, nairid uses the current directory if it is the top folder of a git repository, and otherwise runs in no-repo mode with git operations disabled. Give it up to 5 times for an agent with several GitHub repositories of one owner: the first is the home repository and names the agent, unless NAIRI_AGENT_ID is set"`
	Version           bool     `long:"version" short:"v" description:"Show version information"`
}

func main() {
	var opts Options
	parser := flags.NewParser(&opts, flags.Default)

	_, err := parser.Parse()
	if err != nil {
		if flagsErr, ok := err.(*flags.Error); ok && flagsErr.Type == flags.ErrHelp {
			os.Exit(0)
		}
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	// Handle version flag
	if opts.Version {
		fmt.Printf("%s\n", core.GetVersion())
		os.Exit(0)
	}

	// Always enable info level logging
	log.SetLevel(slog.LevelInfo)

	// Log startup information
	log.Info("🚀 nairid starting - version %s", core.GetVersion())
	log.Info("⚙️  Configuration: agent=%s, permission_mode=%s", opts.Agent, func() string {
		if opts.BypassPermissions {
			return "bypassPermissions"
		}
		return "acceptEdits"
	}())
	if opts.Model != "" {
		log.Info("⚙️  Model: %s", opts.Model)
	}
	cwd, err := os.Getwd()
	if err == nil {
		log.Info("📁 Working directory: %s", cwd)
	}

	// Acquire directory lock to prevent multiple instances in same directory
	dirLock, err := utils.NewDirLock("")
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error creating directory lock: %v\n", err)
		os.Exit(1)
	}

	if err := dirLock.TryLock(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	// Ensure lock is released on program exit
	defer func() {
		if unlockErr := dirLock.Unlock(); unlockErr != nil {
			fmt.Fprintf(os.Stderr, "Warning: Failed to release directory lock: %v\n", unlockErr)
		}
	}()

	// Before anything reads or writes there.
	moveRenamedDirs(dirLock)

	// Determine permission mode based on flag
	permissionMode := "acceptEdits"
	if opts.BypassPermissions {
		permissionMode = "bypassPermissions"
		fmt.Fprintf(
			os.Stderr,
			"Warning: --claude-bypass-permissions flag should only be used in a controlled, sandbox environment. Otherwise, anyone from Slack will have access to your entire system\n",
		)
	}

	// OpenCode only supports bypassPermissions mode
	if opts.Agent == "opencode" && permissionMode != "bypassPermissions" {
		fmt.Fprintf(
			os.Stderr,
			"Error: OpenCode only supports bypassPermissions mode. Use --claude-bypass-permissions flag.\n",
		)
		os.Exit(1)
	}

	cmdRunner, err := NewCmdRunner(opts.Agent, permissionMode, opts.Model, opts.Repo)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error initializing CmdRunner: %v\n", err)
		os.Exit(1)
	}

	// Store locks in cmdRunner for cleanup
	cmdRunner.dirLock = dirLock

	// Setup program-wide logging from start
	logPath, err := cmdRunner.setupProgramLogging()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error setting up program logging: %v\n", err)
		os.Exit(1)
	}
	if logPath == "" {
		log.Info("📝 Logging to stdout only (%s=false)", log.FilesVariable)
	} else {
		log.Info("📝 Logging to: %s", logPath)
	}

	// If in repo mode and repo path differs from cwd, acquire separate repository lock
	// (If repo path == cwd, the dirLock already covers it)
	repoCtx := cmdRunner.appState.GetRepositoryContext()
	if repoCtx.IsRepoMode && repoCtx.RepoPath != cwd {
		repoLock, err := utils.NewDirLock(repoCtx.RepoPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error creating repository lock: %v\n", err)
			os.Exit(1)
		}

		if err := repoLock.TryLock(); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}

		cmdRunner.repoLock = repoLock
		log.Info("🔒 Acquired repository lock on %s", repoCtx.RepoPath)

		// Ensure repo lock is released on program exit
		defer func() {
			if unlockErr := repoLock.Unlock(); unlockErr != nil {
				fmt.Fprintf(os.Stderr, "Warning: Failed to release repository lock: %v\n", unlockErr)
			}
		}()
	}
	otherRepoLocks, err := lockOtherRepoFolders(cmdRunner.repoFolders, cwd)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	defer unlockRepoFolders(otherRepoLocks)

	// Acquire namespace lock to prevent two instances with the same namespace from
	// corrupting shared state. Fails loudly if another instance is already running.
	if repoCtx.IsRepoMode {
		namespaceLock, err := acquireNamespaceLock(cmdRunner)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		if namespaceLock != nil {
			cmdRunner.namespaceLock = namespaceLock
			defer func() {
				if unlockErr := namespaceLock.Unlock(); unlockErr != nil {
					fmt.Fprintf(os.Stderr, "Warning: Failed to release namespace lock: %v\n", unlockErr)
				}
			}()
		}
	}

	checksStarted := time.Now()
	// Validate Git environment and cleanup stale branches/worktrees (only if in repo mode)
	if repoCtx.IsRepoMode {
		// Apply the latest GitHub token to the git remote URL before validation.
		// The periodic refresh hook only fires after 1 minute, but we need the token
		// applied now so ValidateRemoteAccess() doesn't fail with a stale token
		// baked into the remote URL from a previous session.
		cmdRunner.gitUseCase.GithubTokenUpdateHook()

		err = cmdRunner.gitUseCase.ValidateGitEnvironment()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Git environment validation failed: %v\n", err)
			os.Exit(1)
		}
		if err := checkOtherReposReadable(cmdRunner.repoFolders); err != nil {
			fmt.Fprintf(os.Stderr, "Git environment validation failed: %v\n", err)
			os.Exit(1)
		}
		if err := guardRepoFolders(cmdRunner.gitUseCase, cmdRunner.repoFolders); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}

		cmdRunner.gitUseCase.InstallPushGuard()
		cmdRunner.recoverJobs(true)

		// Cleanup orphaned worktrees first (must happen before branch cleanup)
		// Worktrees lock branches, so we must remove worktrees before deleting their branches
		err = cmdRunner.gitUseCase.CleanupOrphanedWorktrees()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Warning: Failed to cleanup orphaned worktrees: %v\n", err)
			// Don't exit - this is not critical for agent operation
		}

		err = cmdRunner.gitUseCase.CleanupStaleBranches()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Warning: Failed to cleanup stale branches: %v\n", err)
			// Don't exit - this is not critical for agent operation
		}

		if cmdRunner.jobFolders != nil {
			if err := cmdRunner.jobFolders.CleanupOrphanedJobFolders(); err != nil {
				log.Warn("⚠️ Failed to clean up job folders: %v", err)
			}
		}
	}

	cmdRunner.startup.gitChecks = time.Since(checksStarted)

	log.Info("🌐 WebSocket URL: %s", cmdRunner.wsURL)
	log.Info("🔑 Agent ID: %s", cmdRunner.agentID)

	endedJobsCtx, endedJobsCancel := context.WithCancel(context.Background())
	defer endedJobsCancel()
	cmdRunner.startEndedJobCleanupRoutine(endedJobsCtx)

	// Start periodic cleanup routine (runs every 10 minutes) - only in repo mode
	if repoCtx.IsRepoMode {
		cleanupCtx, cleanupCancel := context.WithCancel(context.Background())
		defer cleanupCancel()
		cmdRunner.startCleanupRoutine(cleanupCtx)
	}

	// Set up deferred cleanup
	defer func() {
		// First, while the turns can still finish and the log file is open. The worker pools are not stopped
		// after it: their processors wait on job channels, and the process exits anyway.
		cmdRunner.shutDown()

		if cmdRunner.gitUseCase.GetWorktreePool() != nil {
			cmdRunner.gitUseCase.GetWorktreePool().Stop()
			log.Info("🏊 Worktree pool stopped")
		}

		// Stop environment manager periodic refresh
		if cmdRunner.envManager != nil {
			cmdRunner.envManager.Stop()
		}

		// Close rotating writer to prevent file handle leak
		if cmdRunner.rotatingWriter != nil {
			if err := cmdRunner.rotatingWriter.Close(); err != nil {
				fmt.Fprintf(os.Stderr, "Warning: Failed to close log files: %v\n", err)
			}
		}

		if cmdRunner.rotatingWriter != nil {
			fmt.Fprintf(
				os.Stderr,
				"\n📝 App execution finished, logs for this session are in %s\n",
				cmdRunner.rotatingWriter.GetCurrentLogPath(),
			)
		}
	}()

	shutdownCtx, stopShutdownSignals := newShutdownContext()
	defer stopShutdownSignals()
	go func() {
		<-shutdownCtx.Done()
		// A turn that errors from here on was cut by the shutdown; recovery reruns it.
		handlers.MarkShuttingDown()
	}()

	go wake.NewDetector(wake.SystemClock, wakeCheckInterval, wakeThreshold).Watch(shutdownCtx, cmdRunner.onWake)

	// Start Socket.IO client with backoff retry
	cmdRunner.startSocketIOClientWithRetry(shutdownCtx, cmdRunner.wsURL, cmdRunner.nairiAPIKey)
}

// shutdownSignals end nairid gracefully: SIGTERM is what docker stop and systemd send. The
// socket.io engine package catches SIGINT and SIGTERM itself in an init() and only closes the
// socket, so without our own handler a SIGTERM just made nairid reconnect.
var shutdownSignals = []os.Signal{os.Interrupt, syscall.SIGTERM}

// newShutdownContext is cancelled by the first shutdown signal, for the whole connection lifetime,
// including the backoff between connection attempts.
func newShutdownContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), shutdownSignals...)
}

// refreshConfig applies the env vars, rules, MCP servers and skills the backend has now, sent when
// the agent's config changes in Nairi.
func (cr *CmdRunner) refreshConfig() {
	cr.configRefreshMu.Lock()
	defer cr.configRefreshMu.Unlock()
	log.Info("🔄 Refreshing the agent config")
	if err := fetchAndApplyEnvVars(cr.agentsApiClient, cr.envManager); err != nil {
		log.Warn("🔄 Failed to refresh env vars: %v", err)
	}
	if cr.memorySyncer != nil {
		ctx, cancel := context.WithTimeout(context.Background(), memory.BeforeWorkTimeout)
		cr.memorySyncer.Sync(ctx, nil)
		cancel()
	}
	if err := cr.mcpConfig.refresh(); err != nil {
		log.Error("❌ Failed to refresh the agent config: %v", err)
		return
	}
	log.Info("✅ Refreshed the agent config, new turns use it")
}

const (
	wakeCheckInterval = time.Second
	// wakeThreshold is how far one clock check must overrun wakeCheckInterval to count as a wake.
	wakeThreshold = 5 * time.Second
)

// errWoke ends a connection made before a pause, so the loop reconnects without a backoff.
var errWoke = errors.New("woke from a pause")

// onWake runs when the machine wakes from a pause, or after nairid was stopped for a while. The socket
// still looks connected though the backend has likely dropped it, and the periodic refreshes are behind.
func (cr *CmdRunner) onWake(elapsed time.Duration) {
	log.Info(
		"⏰ Woke from a pause: a %s clock check took %s, reconnecting and refreshing now",
		wakeCheckInterval, elapsed.Round(time.Millisecond),
	)
	select {
	case cr.woke <- struct{}{}:
	default:
	}
	if err := cr.envManager.Reload(); err != nil {
		log.Error("❌ Failed to reload environment variables after the pause: %v", err)
	}
	if pool := cr.gitUseCase.GetWorktreePool(); pool != nil {
		pool.RefreshSoon()
	}
}

// reconnectBackoffInitial and reconnectBackoffMax bound the wait between connection attempts; swapped
// out in tests.
var (
	reconnectBackoffInitial = 2 * time.Second
	reconnectBackoffMax     = 10 * time.Second
)

// startSocketIOClientWithRetry wraps startSocketIOClient with exponential backoff retry logic. A wake
// from a pause skips the backoff. It returns once ctx is cancelled.
func (cr *CmdRunner) startSocketIOClientWithRetry(ctx context.Context, serverURLStr, apiKey string) {
	// Configure exponential backoff with unlimited retries
	expBackoff := backoff.NewExponentialBackOff()
	expBackoff.InitialInterval = reconnectBackoffInitial
	expBackoff.MaxInterval = reconnectBackoffMax
	expBackoff.MaxElapsedTime = 0 // No time limit
	expBackoff.Reset()            // the constructor already took the default initial interval

	cr.startup.socketConnecting()
	for attempt := 1; ; attempt++ {
		log.Info("🔄 Connection attempt %d", attempt)
		err := cr.startSocketIOClient(ctx, serverURLStr, apiKey)
		if ctx.Err() != nil {
			log.Info("🔌 Shutdown signal received, stopped connecting")
			return
		}
		if errors.Is(err, errWoke) {
			expBackoff.Reset()
			continue
		}
		log.Error("❌ Connection attempt %d failed: %v", attempt, err)

		next := expBackoff.NextBackOff()
		log.Info("⏳ Retrying in %v...", next)
		select {
		case <-ctx.Done():
			log.Info("🔌 Shutdown signal received, stopped connecting")
			return
		case <-time.After(next):
		case <-cr.woke:
			log.Info("⏰ Woke during the reconnect backoff, connecting now")
			expBackoff.Reset()
		}
	}
}

// socketHandshakeHeaders authenticates the connection. The version tells the backend this nairid
// handles refresh_config_v1, so it stops asking older ones to refresh.
func socketHandshakeHeaders(apiKey, ccagentID, repoIdentifier, agentID string) map[string][]string {
	return map[string][]string{
		"X-CCAGENT-API-KEY":         {apiKey},
		"X-CCAGENT-ID":              {ccagentID},
		"X-CCAGENT-REPO":            {repoIdentifier},
		"X-AGENT-ID":                {agentID},
		clients.NairidVersionHeader: {core.GetVersion()},
	}
}

// startSocketIOClient connects and serves until a runtime error or a wake from a pause (errWoke), or
// until ctx is cancelled by a shutdown signal.
func (cr *CmdRunner) startSocketIOClient(ctx context.Context, serverURLStr, apiKey string) error {
	log.Info("📋 Starting to connect to Socket.IO server at %s", serverURLStr)

	// Set up Socket.IO client options
	opts := socket.DefaultOptions()
	opts.SetTransports(types.NewSet(socketio.Polling, socket.WebSocket))

	// Disable automatic reconnection - handle reconnection externally with backoff
	opts.SetReconnection(false)

	// Get repository identifier from app state (set during git validation, or empty in no-repo mode)
	repoContext := cr.appState.GetRepositoryContext()
	repoIdentifier := repoContext.RepositoryIdentifier

	// Determine agent ID value - use env var if set, otherwise use repo identifier
	// Support legacy EKSEC_AGENT_ID for backwards compatibility
	agentID := cr.envManager.Get("NAIRI_AGENT_ID")
	if agentID == "" {
		agentID = cr.envManager.Get("EKSEC_AGENT_ID") // Legacy env var
	}
	if agentID == "" {
		if repoIdentifier != "" {
			agentID = repoIdentifier
			log.Info("📋 Using repository identifier as agent ID: %s", agentID)
		} else {
			return fmt.Errorf("NAIRI_AGENT_ID environment variable is required in no-repo mode")
		}
	} else {
		log.Info("📋 Using NAIRI_AGENT_ID from environment: %s", agentID)
	}

	opts.SetExtraHeaders(socketHandshakeHeaders(apiKey, cr.agentID, repoIdentifier, agentID))

	manager := socket.NewManager(serverURLStr, opts)
	socketClient := manager.Socket("/", opts)

	// Start MessageSender goroutine
	go cr.messageSender.Run(socketClient)
	log.Info("📤 Started MessageSender goroutine")

	// Start MessagePoller for HTTP redundancy
	cr.messagePoller.Start()
	log.Info("📡 Started MessagePoller goroutine")

	// Use persistent worker pools across reconnects
	instantWorkerPool := cr.instantWorkerPool

	// Track connection state for auth failure detection
	connected := make(chan bool, 1)
	connectionError := make(chan error, 1)
	runtimeErrorChan := make(chan error, 1) // Errors after successful connection

	// Connection event handlers
	var err error
	err = socketClient.On("connect", func(args ...any) {
		log.Info("✅ Connected to Socket.IO server, socket ID: %s", socketClient.Id())
		cr.connectionState.SetConnected(true)
		cr.idleReporter.Connected(socketClient)
		cr.messageSender.Reconnected()
		cr.startup.socketConnected()
		connected <- true
	})
	utils.AssertInvariant(err == nil, fmt.Sprintf("Failed to set up connect handler: %v", err))

	err = socketClient.On("connect_error", func(args ...any) {
		log.Error("❌ Socket.IO connection error: %v", args)
		connectionError <- fmt.Errorf("socket.io connection error: %v", args)
	})
	utils.AssertInvariant(err == nil, fmt.Sprintf("Failed to set up connect_error handler: %v", err))

	err = socketClient.On("disconnect", func(args ...any) {
		log.Info("🔌 Socket.IO disconnected: %v", args)
		cr.connectionState.SetConnected(false)
		cr.idleReporter.Disconnected(socketClient)

		// Send disconnect error to trigger reconnection
		reason := "unknown"
		if len(args) > 0 {
			reason = fmt.Sprintf("%v", args[0])
		}

		select {
		case runtimeErrorChan <- fmt.Errorf("socket disconnected: %s", reason):
		default:
			// Channel full, ignore
		}
	})
	utils.AssertInvariant(err == nil, fmt.Sprintf("Failed to set up disconnect handler: %v", err))

	// Set up message handler for cc_message event
	err = socketClient.On("cc_message", func(data ...any) {
		if len(data) == 0 {
			log.Info("❌ No data received for cc_message event")
			return
		}

		var msg models.BaseMessage
		msgBytes, err := json.Marshal(data[0])
		if err != nil {
			log.Info("❌ Failed to marshal message data: %v", err)
			return
		}

		err = json.Unmarshal(msgBytes, &msg)
		if err != nil {
			log.Info("❌ Failed to unmarshal message data: %v", err)
			return
		}

		log.Info("📨 Received message type: %s", msg.Type)

		// Route messages to appropriate handler
		switch msg.Type {
		case models.MessageTypeStartConversation, models.MessageTypeUserMessage:
			// Persist message to queue BEFORE submitting for crash recovery.
			// This covers the edge case where the agent is down for >1 hour
			// and unacked messages expire from the backend's polling window.
			if err := cr.messageHandler.PersistQueuedMessage(msg); err != nil {
				log.Error("❌ Failed to persist queued message: %v", err)
			}

			// Route through dispatcher for per-job sequential processing.
			// Do NOT ack here — acking happens after the message is fully processed
			// inside HandleMessage. This ensures crash safety: if we crash before
			// processing, the message stays unacked and will be re-delivered by the
			// HTTP poller.
			cr.dispatcher.Dispatch(msg)
		case models.MessageTypeCheckIdleJobs:
			// PR status checks can run in parallel without blocking conversations
			instantWorkerPool.Submit(func() {
				cr.messageHandler.HandleMessage(msg)
			})
		case models.MessageTypeStopTurn:
			// Not in a pool: a stop must not wait behind turns or idle checks.
			go cr.messageHandler.HandleMessage(msg)
		case models.MessageTypeRefreshConfig:
			// Not through the dispatcher: there is no job, and turns must not wait on downloads.
			go cr.refreshConfig()
		case models.MessageTypeUploadFiles, models.MessageTypeDownloadFiles:
			// The turn that asked is running and waits for it, so not behind that job's queue.
			go cr.messageHandler.HandleMessage(msg)
		default:
			// Route other message types through dispatcher
			cr.dispatcher.Dispatch(msg)
		}
	})
	utils.AssertInvariant(err == nil, fmt.Sprintf("Failed to set up cc_message handler: %v", err))

	// Wait for initial connection or detect auth failure
	// Wait up to 10 seconds for initial connection
	select {
	case <-connected:
		log.Info("✅ Successfully authenticated with Socket.IO server")
		cr.messagePoller.PollAfterConnect()
	case err := <-connectionError:
		socketClient.Disconnect()
		return err
	case <-ctx.Done():
		socketClient.Disconnect()
		return nil
	case <-cr.woke:
		log.Info("🔌 Dropping the connection attempt from before the pause")
		socketClient.Disconnect()
		return errWoke
	case <-time.After(10 * time.Second):
		socketClient.Disconnect()
		return fmt.Errorf("connection timeout - server may have rejected authentication")
	}

	// Connection appears stable if not immediately disconnected within 5s (legacy guard removed)
	time.AfterFunc(5*time.Second, func() {
		log.Info("✅ Connection appears stable, continuing normal operation")
	})

	// Start ping routine once connected
	pingCtx, pingCancel := context.WithCancel(context.Background())
	defer pingCancel()
	cr.startPingRoutine(pingCtx, socketClient, runtimeErrorChan)

	// Wait for a shutdown signal or runtime error
	select {
	case <-ctx.Done():
		log.Info("🔌 Shutdown signal received, closing Socket.IO connection...")
		socketClient.Disconnect()
		return nil
	case err := <-runtimeErrorChan:
		log.Error("❌ Runtime error occurred: %v", err)
		socketClient.Disconnect()
		return err
	case <-cr.woke:
		log.Info("🔌 Dropping the connection from before the pause")
		socketClient.Disconnect()
		return errWoke
	}
}

// moveRenamedDirs moves nairid's folders from their old eksecd names to the new ones. One that can't move now stays
// in use under its old name.
func moveRenamedDirs(dirLock *utils.DirLock) {
	if err := env.MoveDefaultConfigDir(dirLock.OtherInstanceRunning); err != nil {
		log.Warn("⚠️ The config folder is not fully moved to its new name: %v", err)
	}
	if err := env.AttachmentsDir.Move(dirLock.OtherInstanceRunning); err != nil {
		log.Warn("⚠️ The attachments folder is not fully moved to its new name: %v", err)
	}
}

// acquireNamespaceLock creates and acquires a lock on the worktree namespace directory.
// Returns the lock (caller must defer Unlock), or nil if the lock could not be created
// (e.g., NamespaceLockPath failed). Returns an error if another instance holds the lock.
func acquireNamespaceLock(cr *CmdRunner) (*utils.DirLock, error) {
	path, err := cr.gitUseCase.NamespaceLockPath()
	if err != nil {
		return nil, nil // non-fatal: can't determine path, skip locking
	}

	lock, err := utils.NewDirLock(path)
	if err != nil {
		return nil, fmt.Errorf("failed to create namespace lock: %w", err)
	}

	if err := lock.TryLock(); err != nil {
		return nil, fmt.Errorf("another nairid instance is already running with the same namespace (%s). "+
			"Set NAIRI_AGENT_ID to a unique value for each instance", cr.instanceNamespace)
	}

	log.Info("🔒 Acquired namespace lock for worktree isolation: %s", cr.instanceNamespace)
	return lock, nil
}

func (cr *CmdRunner) setupProgramLogging() (string, error) {
	// Get config directory
	configDir, err := env.GetConfigDir()
	if err != nil {
		return "", fmt.Errorf("failed to get config directory: %w", err)
	}

	// Create logs directory (namespaced per instance to prevent cross-instance cleanup races)
	var logsDir string
	if cr.instanceNamespace != "" {
		instanceDir, _ := env.NamespacedInstanceDir(configDir, cr.instanceNamespace)
		logsDir = env.NamespacedLogsDir(instanceDir)
	} else {
		logsDir = filepath.Join(configDir, "logs")
	}

	cr.daemonLogsDir = logsDir

	if !log.FilesEnabled() {
		log.RemoveExpiredFiles(logsDir, daemonLogPrefix+"-", ".log", "", time.Now())
		log.RemoveExpiredFiles(logsDir, oldDaemonLogPrefix+"-", ".log", "", time.Now())
		return "", nil
	}

	// Set up rotating writer with 10MB file size limit
	rotatingWriter, err := log.NewRotatingWriter(log.RotatingWriterConfig{
		LogDir:        logsDir,
		MaxFileSize:   10 * 1024 * 1024,
		FilePrefix:    daemonLogPrefix,
		Stdout:        os.Stdout,
		RetentionDays: log.FileRetentionDays,
	})
	if err != nil {
		return "", fmt.Errorf("failed to create rotating writer: %w", err)
	}

	// Store rotating writer reference for cleanup
	cr.rotatingWriter = rotatingWriter

	// Set the rotating writer as the log output
	log.SetWriter(rotatingWriter)

	return rotatingWriter.GetCurrentLogPath(), nil
}

func (cr *CmdRunner) startPingRoutine(ctx context.Context, socketClient *socket.Socket, runtimeErrorChan chan<- error) {
	log.Info("📋 Starting ping routine")
	go func() {
		ticker := time.NewTicker(2 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				log.Info("📋 Ping routine stopped")
				return
			case <-ticker.C:
				// Check if socket is still connected
				if !socketClient.Connected() {
					log.Error("❌ Socket disconnected, stopping ping routine")
					select {
					case runtimeErrorChan <- fmt.Errorf("socket disconnected during ping"):
					default:
						// Channel full, ignore
					}
					return
				}

				log.Info("💓 Sending ping to server")
				if err := socketClient.Emit("ping"); err != nil {
					log.Error("❌ Failed to send ping: %v", err)
					select {
					case runtimeErrorChan <- fmt.Errorf("failed to send ping: %w", err):
					default:
						// Channel full, ignore
					}
					return
				}
				cr.idleReporter.Resend()
			}
		}
	}()
}

// daemonLogPrefix starts the name of each daemon log file.
const daemonLogPrefix = "nairid"

// oldDaemonLogPrefix starts the names of the daemon logs older versions left.
const oldDaemonLogPrefix = "eksecd"

// sessionLogPrefixes start the names of the CLI session logs to remove when log files are off. cursor-session- stays
// after the Cursor harness went, so its old logs, which hold prompts, are still removed.
var sessionLogPrefixes = []string{"claude-session-", "codex-session-", "cursor-session-", "opencode-session-"}

// sessionLogDir is the folder for CLI session logs, or "" when nairid writes no log files; then the session
// logs left from before are removed.
func sessionLogDir(configDir string) string {
	dir := filepath.Join(configDir, "logs")
	if log.FilesEnabled() {
		return dir
	}
	for _, prefix := range sessionLogPrefixes {
		log.RemoveExpiredFiles(dir, prefix, ".log", "", time.Now())
	}
	return ""
}

const (
	// endedJobCleanupInterval is how often nairid removes what its ended jobs left.
	endedJobCleanupInterval = time.Hour
	// endedJobGrace keeps a folder that changed this recently, such as one made for a job that is starting.
	endedJobGrace = 2 * time.Hour
	// endedJobKeepDays is how long after its last turn an ended job can go on in its saved session.
	endedJobKeepDays = 30
)

// startEndedJobCleanupRoutine removes, now and every endedJobCleanupInterval, what jobs nairid no longer
// holds left behind, whichever way they ended: their outbound attachment folders and CLI sessions, and
// expired session logs.
func (cr *CmdRunner) startEndedJobCleanupRoutine(ctx context.Context) {
	go func() {
		reportUnsupported := true
		cr.cleanupEndedJobs(&reportUnsupported)
		ticker := time.NewTicker(endedJobCleanupInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				cr.cleanupEndedJobs(&reportUnsupported)
			}
		}
	}()
}

func (cr *CmdRunner) cleanupEndedJobs(reportUnsupported *bool) {
	if hold := cr.appState.CleanupHold(); hold != "" {
		log.Error("🛑 Skipping the clean-up of ended jobs: %s", hold)
	} else {
		cr.removeWhatEndedJobsLeft(reportUnsupported)
	}

	if cr.daemonLogsDir != "" {
		expired := time.Now().AddDate(0, 0, -log.FileRetentionDays)
		log.RemoveExpiredFiles(cr.daemonLogsDir, oldDaemonLogPrefix+"-", ".log", "", expired)
	}
	if err := cr.cliAgent.CleanupOldLogs(log.FileRetentionDays); err != nil {
		log.Warn("⚠️ Periodic session log cleanup failed: %v", err)
	}
}

func (cr *CmdRunner) removeWhatEndedJobsLeft(reportUnsupported *bool) {
	forgotten, err := cr.appState.ForgetEndedJobs(time.Now().AddDate(0, 0, -endedJobKeepDays))
	if err != nil {
		log.Warn("⚠️ Failed to save which ended jobs were forgotten: %v", err)
	}
	if forgotten > 0 {
		log.Info("🧹 Forgot %d jobs that ended more than %d days ago", forgotten, endedJobKeepDays)
	}
	keptJobIDs := cr.appState.KeptJobIDs()
	modifiedBefore := time.Now().Add(-endedJobGrace)

	cr.removeEndedAttachments(modifiedBefore)

	if cr.appState.GetRepositoryContext().IsRepoMode {
		cr.removeEndedSessions(keptJobIDs, modifiedBefore, reportUnsupported)
	}
}

// Every nairid instance of one config folder saves to the same attachments folder, so a job is ended only
// when no instance holds it.
func (cr *CmdRunner) removeEndedAttachments(modifiedBefore time.Time) {
	heldByOtherInstances, err := cr.appState.JobsHeldByOtherInstances()
	if err != nil {
		log.Warn("⚠️ Keeping the attachment folders of ended jobs: %v", err)
		return
	}
	heldByAnyInstance := func(jobID string) bool {
		_, heldHere := cr.appState.GetJobData(jobID)
		return heldHere || heldByOtherInstances[jobID]
	}

	removed, err := utils.RemoveEndedJobAttachments(heldByAnyInstance, modifiedBefore)
	if removed > 0 {
		log.Info("🧹 Removed the attachment folders of %d ended jobs", removed)
	}
	if err != nil {
		log.Warn("⚠️ Failed to remove attachments of ended jobs: %v", err)
	}

	isKept := func(jobID string) bool { return cr.appState.KeptJobIDs()[jobID] || heldByOtherInstances[jobID] }
	hasEnded := func(jobID string) bool { return cr.appState.KeptJobIDs()[jobID] && !heldByAnyInstance(jobID) }
	removed, err = utils.RemoveOldReceivedFiles(hasEnded, isKept, modifiedBefore, time.Now().AddDate(0, 0, -endedJobKeepDays))
	if removed > 0 {
		log.Info("🧹 Removed %d folders of files that ended jobs were sent", removed)
	}
	if err != nil {
		log.Warn("⚠️ Failed to remove files that ended jobs were sent: %v", err)
	}
}

func (cr *CmdRunner) removeEndedSessions(activeJobIDs map[string]bool, modifiedBefore time.Time, reportUnsupported *bool) {
	jobBases, err := cr.gitUseCase.WorktreeBasePaths()
	if err != nil {
		log.Warn("⚠️ Failed to find the worktree folders for session cleanup: %v", err)
		return
	}
	jobFoldersRoots, err := cr.gitUseCase.AllJobFoldersRoots()
	if err != nil {
		log.Warn("⚠️ Failed to find the job folders for session cleanup: %v", err)
		return
	}
	jobBases = append(jobBases, jobFoldersRoots...)
	removed, err := cr.cliAgent.RemoveEndedSessions(jobBases, activeJobIDs, modifiedBefore)
	if removed > 0 {
		log.Info("🧹 Removed the %s sessions of %d ended jobs", cr.cliAgent.AgentName(), removed)
	}
	switch {
	case errors.Is(err, services.ErrSessionCleanupUnsupported):
		if *reportUnsupported {
			log.Info("📋 %s keeps the saved sessions of ended jobs: %v", cr.cliAgent.AgentName(), err)
			*reportUnsupported = false
		}
	case err != nil:
		log.Warn("⚠️ Failed to remove the sessions of ended jobs: %v", err)
	}
}

func (cr *CmdRunner) startCleanupRoutine(ctx context.Context) {
	interval := min(10*time.Minute, handlers.JobIdleTime())
	log.Info("🧹 Starting periodic cleanup routine (every %s)", interval)
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				log.Info("🧹 Cleanup routine stopped")
				return
			case <-ticker.C:
				log.Info("🧹 Running periodic cleanup...")
				if err := cr.gitUseCase.CleanupOrphanedWorktrees(); err != nil {
					log.Warn("⚠️ Periodic worktree cleanup failed: %v", err)
				}
				if err := cr.gitUseCase.CleanupStaleBranches(); err != nil {
					log.Warn("⚠️ Periodic branch cleanup failed: %v", err)
				}
				if cr.jobFolders != nil {
					if err := cr.jobFolders.CleanupOrphanedJobFolders(); err != nil {
						log.Warn("⚠️ Periodic job folder cleanup failed: %v", err)
					}
				}
			}
		}
	}()
}
