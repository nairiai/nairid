// Package clients provides utilities for spawning agent processes.
package clients

import (
	"context"
	"log"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

var repoMode atomic.Bool

// SetRepoMode tells agent commands whether nairid was started with a repository. Without one, the
// tool gets nothing new about git.
func SetRepoMode(isRepoMode bool) {
	repoMode.Store(isRepoMode)
}

func IsRepoMode() bool {
	return repoMode.Load()
}

var memoryDir atomic.Value

// SetMemoryDir gives the coding tool the agent's memory folder to work in; "" takes it away.
func SetMemoryDir(dir string) {
	memoryDir.Store(dir)
}

// MemoryDir is the agent's memory folder, or "" while memory is off.
func MemoryDir() string {
	dir, _ := memoryDir.Load().(string)
	return dir
}

// ExtraDirs are the folders outside its own that the coding tool may write to.
func ExtraDirs(outboundDir string) []string {
	var dirs []string
	for _, dir := range []string{outboundDir, MemoryDir()} {
		if dir != "" {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

// disableAutoMemoryVariable turns off Claude Code's own memory, which would never reach Nairi.
const disableAutoMemoryVariable = "CLAUDE_CODE_DISABLE_AUTO_MEMORY"

// PushGuardVariable is set for the coding tool only, never for nairid's own git. nairid's pre-push hook
// refuses a push to the default branch only when it is set. Codex drops names with KEY, SECRET or TOKEN.
const PushGuardVariable = "NAIRI_PUSH_GUARD"

// GitCeilingVariable is set for the coding tool of a job laid out in a job folder only.
const GitCeilingVariable = "GIT_CEILING_DIRECTORIES"

type gitCeilingKey struct{}

// WithGitCeiling has the coding tool started with ctx run with GIT_CEILING_DIRECTORIES=dir: git run in a folder
// below dir that is no repository says so, instead of taking a repository that dir is in.
func WithGitCeiling(ctx context.Context, dir string) context.Context {
	return context.WithValue(ctx, gitCeilingKey{}, dir)
}

func withGitCeiling(ctx context.Context, env []string) []string {
	dir, _ := ctx.Value(gitCeilingKey{}).(string)
	if dir == "" {
		return env
	}
	env = slices.DeleteFunc(env, func(entry string) bool { return strings.HasPrefix(entry, GitCeilingVariable+"=") })
	return append(env, GitCeilingVariable+"="+dir)
}

// Must outlast the whole stop signal ladder in process_unix.go; then Go kills the leader itself.
const WaitDelayAfterCancel = 40 * time.Second

// DefaultSessionTimeout is the fallback maximum duration an agent CLI session
// can run before being killed. Prefer SessionTimeout() at runtime, which
// honours the NAIRI_MAX_SESSION_MS env var override.
const DefaultSessionTimeout = 1 * time.Hour

// Bounds for a per-agent timeout sent by the backend. The env var is not clamped:
// it is the operator's own setting.
const (
	MinAgentSessionTimeout = 10 * time.Minute
	MaxAgentSessionTimeout = 24 * time.Hour
)

// BlockedEnvVars lists environment variables that should never be passed to agent processes.
// These contain sensitive credentials or nairid-internal config that agents should not see.
var BlockedEnvVars = map[string]bool{
	"NAIRI_API_KEY":           true,
	"NAIRI_WS_API_URL":        true,
	"NAIRI_MAX_SESSION_MS":    true, // nairid-only config (CLI session timeout)
	"NAIRI_LOG_FILES":         true, // nairid-only config (log files on or off)
	"NAIRI_SHUTDOWN_DRAIN_MS": true, // nairid-only config (wait for running turns on shutdown)
	"EKSEC_API_KEY":           true, // Legacy env var
	"EKSEC_WS_API_URL":        true, // Legacy env var
	"EKSEC_MAX_SESSION_MS":    true, // Legacy env var
	"CCAGENT_API_KEY":         true, // Legacy env var
	"CCAGENT_WS_API_URL":      true, // Legacy env var
	"AGENT_EXEC_USER":         true,
	"AGENT_HTTP_PROXY":        true, // This is for nairid to read, not for agents
}

// SessionTimeout returns the per-CLI-session timeout used to bound a single
// agent invocation (claude, codex, opencode).
//
// Resolution order:
//  1. NAIRI_MAX_SESSION_MS — integer number of milliseconds (must be > 0)
//  2. EKSEC_MAX_SESSION_MS — legacy fallback, same format
//  3. DefaultSessionTimeout (1 hour) when neither is set or the value is invalid
//
// Operators who need long-running single-turn sessions can bump this without
// recompiling nairid. The value is read on every call so a deployment can pick
// up changes by restarting the daemon.
func SessionTimeout() time.Duration {
	raw := os.Getenv("NAIRI_MAX_SESSION_MS")
	source := "NAIRI_MAX_SESSION_MS"
	if raw == "" {
		raw = os.Getenv("EKSEC_MAX_SESSION_MS")
		source = "EKSEC_MAX_SESSION_MS"
	}
	if raw == "" {
		return DefaultSessionTimeout
	}

	ms, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || ms <= 0 {
		log.Printf("[SessionTimeout] invalid %s=%q, falling back to default %s", source, raw, DefaultSessionTimeout)
		return DefaultSessionTimeout
	}

	return time.Duration(ms) * time.Millisecond
}

// ResolveSessionTimeout is the timeout for one run: the agent's own value when the
// backend sent one (> 0), clamped to [MinAgentSessionTimeout, MaxAgentSessionTimeout],
// otherwise SessionTimeout().
func ResolveSessionTimeout(agentTimeoutMs int64) time.Duration {
	if agentTimeoutMs <= 0 {
		return SessionTimeout()
	}
	if agentTimeoutMs > MaxAgentSessionTimeout.Milliseconds() {
		return MaxAgentSessionTimeout
	}
	if agentTimeoutMs < MinAgentSessionTimeout.Milliseconds() {
		return MinAgentSessionTimeout
	}
	return time.Duration(agentTimeoutMs) * time.Millisecond
}

// SessionTimeoutOr returns perCall when set, otherwise SessionTimeout().
func SessionTimeoutOr(perCall time.Duration) time.Duration {
	if perCall > 0 {
		return perCall
	}
	return SessionTimeout()
}

// AgentExecUser returns the configured user for running agent processes.
// Returns empty string if not configured (self-hosted mode).
func AgentExecUser() string {
	return os.Getenv("AGENT_EXEC_USER")
}

// AgentHTTPProxy returns the HTTP proxy URL that agent processes should use.
// This is read from AGENT_HTTP_PROXY and injected into agent processes as HTTP_PROXY/HTTPS_PROXY.
// Returns empty string if not configured.
func AgentHTTPProxy() string {
	return os.Getenv("AGENT_HTTP_PROXY")
}

// BuildAgentCommandWithContext creates an exec.Cmd bound to a context for timeout/cancellation.
// When the context expires, the entire process tree is killed via process group signal.
func BuildAgentCommandWithContext(ctx context.Context, name string, args ...string) *exec.Cmd {
	return BuildAgentCommandWithEnv(ctx, nil, name, args...)
}

// BuildAgentCommandWithEnv is BuildAgentCommandWithContext with more environment variables, which win over the inherited ones.
func BuildAgentCommandWithEnv(ctx context.Context, extraEnv []string, name string, args ...string) *exec.Cmd {
	execUser := AgentExecUser()
	filteredEnv := FilterEnvForAgent(os.Environ())

	// Inject HTTP proxy settings for agent processes if configured
	filteredEnv = InjectProxyEnv(filteredEnv)

	// Claude Code auto-loads the account's claude.ai connectors (Gmail, Drive, Calendar,
	// Slack, ...) on startup. An agent should never silently inherit the account owner's
	// personal connectors, so turn them off for every claude invocation.
	if name == "claude" {
		filteredEnv = append(filteredEnv, "ENABLE_CLAUDEAI_MCP_SERVERS=false")
	}
	if name == "claude" && MemoryDir() != "" {
		filteredEnv = slices.DeleteFunc(filteredEnv, func(entry string) bool {
			return strings.HasPrefix(entry, disableAutoMemoryVariable+"=")
		})
		filteredEnv = append(filteredEnv, disableAutoMemoryVariable+"=1")
	}
	if name == "opencode" {
		filteredEnv = disableNpmAudit(filteredEnv)
	}
	if repoMode.Load() {
		filteredEnv = append(filteredEnv, PushGuardVariable+"=1")
	}
	filteredEnv = withGitCeiling(ctx, filteredEnv)
	filteredEnv = withSlackMCP(ctx, name, filteredEnv)
	filteredEnv = append(filteredEnv, extraEnv...)

	log.Printf("[BuildAgentCommandWithContext] execUser=%q, name=%q", execUser, name)

	if execUser == "" {
		// Self-hosted mode: run as current user
		log.Printf("[BuildAgentCommandWithContext] Self-hosted mode: running %s as current user", name)
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Env = filteredEnv
		configureProcessGroup(cmd)
		return cmd
	}

	// Managed mode: run as specified user via sudo
	filteredEnv = UpdateHomeForUser(filteredEnv, execUser)
	filteredEnv = withUserToolFolders(filteredEnv, execUser)
	if repoMode.Load() {
		filteredEnv = append(filteredEnv, managedGitConfigEnv(completeGitConfigCount(filteredEnv))...)
	}

	shellCmd := buildShellCommand(name, args)
	// sudo's arguments are on a command line that every user of the machine can read, so this key goes by file.
	filteredEnv, shellCmd = slackKeyByFile(ctx, execUser, filteredEnv, shellCmd)
	envArgs := make([]string, 0, len(filteredEnv)+2)
	envArgs = append(envArgs, "env", "-i")
	for _, entry := range filteredEnv {
		envArgs = append(envArgs, shellQuote(entry))
	}
	envCmd := strings.Join(envArgs, " ") + " " + shellCmd

	bashScript := "umask 002 && exec " + envCmd
	sudoArgs := []string{"-u", execUser, "bash", "-c", bashScript}

	log.Printf("[BuildAgentCommandWithContext] Managed mode: running sudo -u %s bash -c '...' (cmd=%s)", execUser, name)
	cmd := exec.CommandContext(ctx, "sudo", sudoArgs...)
	configureProcessGroup(cmd)
	return cmd
}

// sharedToolFolder holds what a person installed for the agent over SSH. The agent can't write to it.
const sharedToolFolder = "/opt/tools/bin"

// userToolFolders is where uv and npm, Go, bun and cargo install tools, under the user's home.
var userToolFolders = []string{".local/bin", "go/bin", ".bun/bin", ".cargo/bin", "bin"}

// withUserToolFolders lets the user run the shared tools and the ones they install by name. The folders go last
// on the PATH, so such a tool never replaces the system's. A npm prefix the operator set stays.
func withUserToolFolders(env []string, username string) []string {
	home := "/home/" + username
	result := make([]string, 0, len(env)+1)
	hasPrefix := false
	for _, e := range env {
		key, _, _ := strings.Cut(e, "=")
		if key == "PATH" {
			e += ":" + sharedToolFolder
			for _, folder := range userToolFolders {
				e += ":" + home + "/" + folder
			}
		}
		hasPrefix = hasPrefix || strings.EqualFold(key, "npm_config_prefix")
		result = append(result, e)
	}
	if hasPrefix {
		return result
	}
	return append(result, "NPM_CONFIG_PREFIX="+home+"/.local")
}

// disableNpmAudit keeps OpenCode from running out of memory: it installs its plugin package with npm inside
// its own process, and npm's audit of that package's thousands of versions can take over 1 GB and block it
// for over a minute. A value the operator set stays.
func disableNpmAudit(env []string) []string {
	for _, e := range env {
		key, _, _ := strings.Cut(e, "=")
		if strings.EqualFold(key, "npm_config_audit") {
			return env
		}
	}
	return append(env, "npm_config_audit=false")
}

// BuildAgentCommandWithContextAndWorkDir creates a context-bound exec.Cmd in the specified working directory.
func BuildAgentCommandWithContextAndWorkDir(ctx context.Context, workDir, name string, args ...string) *exec.Cmd {
	cmd := BuildAgentCommandWithContext(ctx, name, args...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	return cmd
}

// buildShellCommand safely constructs a shell command string with escaped arguments.
func buildShellCommand(name string, args []string) string {
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, name)
	for _, arg := range args {
		parts = append(parts, shellQuote(arg))
	}
	return strings.Join(parts, " ")
}

// shellQuote makes bash pass s through byte for byte.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

// FilterEnvForAgent removes sensitive variables from environment.
// This prevents agent processes from accessing credentials like NAIRI_API_KEY.
func FilterEnvForAgent(env []string) []string {
	return filterEnvForAgent(env, runtime.GOOS == "windows")
}

// Windows env names are case-insensitive, so nairi_api_key there is still the daemon credential.
func filterEnvForAgent(env []string, caseInsensitive bool) []string {
	var filtered []string
	for _, e := range env {
		parts := strings.SplitN(e, "=", 2)
		if len(parts) < 1 {
			continue
		}
		key := parts[0]
		if caseInsensitive {
			key = strings.ToUpper(key)
		}
		if !BlockedEnvVars[key] {
			filtered = append(filtered, e)
		}
	}
	return filtered
}

// UpdateHomeForUser updates the HOME environment variable to point to the specified user's home directory.
// This is necessary when running as a different user to ensure the process can write to its own home
// and find config files like .claude.json for MCP server configurations.
func UpdateHomeForUser(env []string, username string) []string {
	newHome := "/home/" + username
	result := make([]string, 0, len(env)+1)
	foundHome := false

	for _, e := range env {
		if strings.HasPrefix(e, "HOME=") {
			// Replace existing HOME
			result = append(result, "HOME="+newHome)
			foundHome = true
		} else {
			result = append(result, e)
		}
	}

	// Always ensure HOME is set, even if it wasn't in the original environment
	if !foundHome {
		result = append(result, "HOME="+newHome)
	}

	return result
}

// InjectProxyEnv adds HTTP_PROXY and HTTPS_PROXY to the environment if AGENT_HTTP_PROXY is set.
// This ensures agent processes route their traffic through the secret proxy while the
// nairid process itself does not use the proxy (allowing it to reach the backend).
func InjectProxyEnv(env []string) []string {
	proxyURL := AgentHTTPProxy()
	if proxyURL == "" {
		return env
	}

	// Check if HTTP_PROXY or HTTPS_PROXY already exist in env
	hasHTTPProxy := false
	hasHTTPSProxy := false
	hasNoProxy := false
	for _, e := range env {
		if strings.HasPrefix(e, "HTTP_PROXY=") || strings.HasPrefix(e, "http_proxy=") {
			hasHTTPProxy = true
		}
		if strings.HasPrefix(e, "HTTPS_PROXY=") || strings.HasPrefix(e, "https_proxy=") {
			hasHTTPSProxy = true
		}
		if strings.HasPrefix(e, "NO_PROXY=") || strings.HasPrefix(e, "no_proxy=") {
			hasNoProxy = true
		}
	}

	// Only add if not already present (don't override explicit settings)
	if !hasHTTPProxy {
		env = append(env, "HTTP_PROXY="+proxyURL)
		env = append(env, "http_proxy="+proxyURL) // Some tools use lowercase
	}
	if !hasHTTPSProxy {
		env = append(env, "HTTPS_PROXY="+proxyURL)
		env = append(env, "https_proxy="+proxyURL) // Some tools use lowercase
	}

	// Always bypass the proxy for loopback addresses. Some agent CLIs (notably
	// OpenCode v2) run a local background server and connect to it over loopback;
	// if that self-connection is routed through the secret proxy the CLI can never
	// reach its own server and hangs ("Timed out waiting for the background service
	// to start"). Excluding loopback is inert for agents that do not use a local
	// server (OpenCode v1, Claude, Codex), so this is safe for both OpenCode v1 and
	// v2 without any version detection.
	if !hasNoProxy {
		noProxy := "localhost,127.0.0.1,::1"
		env = append(env, "NO_PROXY="+noProxy)
		env = append(env, "no_proxy="+noProxy)
	}

	return env
}

// configureProcessGroup is defined in process_unix.go and process_windows.go

// slackKeyByFile takes the key of the turn's Slack MCP server out of env. The command reads it from a file that only
// the user can read, and deletes that before it starts.
func slackKeyByFile(ctx context.Context, execUser string, env []string, shellCmd string) ([]string, string) {
	server := SlackMCPFrom(ctx)
	if server == nil {
		return env, shellCmd
	}
	env = slices.DeleteFunc(slices.Clone(env), func(entry string) bool {
		return strings.HasPrefix(entry, SlackMCPAuthVariable+"=")
	})
	write := exec.CommandContext(ctx, "sudo", "-u", execUser, "bash", "-c",
		`umask 077 && file=$(mktemp) && cat > "$file" && printf %s "$file"`)
	write.Stdin = strings.NewReader(server.Authorization)
	file, err := write.Output()
	if err != nil {
		log.Printf("❌ Failed to hand the agent its key for the Slack tools, they will not work in this turn: %v", err)
		return env, shellCmd
	}
	path := shellQuote(string(file))
	script := SlackMCPAuthVariable + "=$(cat " + path + "); rm -f " + path + "; export " + SlackMCPAuthVariable +
		"; exec " + shellCmd
	return env, "bash -c " + shellQuote(script)
}
