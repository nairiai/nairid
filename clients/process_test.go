package clients

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestFilterEnvForAgent(t *testing.T) {
	env := []string{
		"PATH=/usr/bin",
		"NAIRI_API_KEY=secret_api_key",
		"ANTHROPIC_API_KEY=sk-ant-xxx",
		"NAIRI_WS_API_URL=wss://api.example.com",
		"AGENT_EXEC_USER=agentrunner",
		"HOME=/home/user",
	}

	filtered := FilterEnvForAgent(env)

	// Check blocked vars are removed
	for _, e := range filtered {
		for blocked := range BlockedEnvVars {
			if strings.HasPrefix(e, blocked+"=") {
				t.Errorf("Blocked var %s should be filtered out, but found: %s", blocked, e)
			}
		}
	}

	// Check allowed vars are preserved
	expectedVars := map[string]bool{
		"PATH":              false,
		"ANTHROPIC_API_KEY": false,
		"HOME":              false,
	}

	for _, e := range filtered {
		for expected := range expectedVars {
			if strings.HasPrefix(e, expected+"=") {
				expectedVars[expected] = true
			}
		}
	}

	for varName, found := range expectedVars {
		if !found {
			t.Errorf("Expected var %s should be preserved but was not found", varName)
		}
	}

	// Verify count: 6 original - 3 blocked = 3 remaining
	if len(filtered) != 3 {
		t.Errorf("Expected 3 filtered vars, got %d", len(filtered))
	}
}

func TestFilterEnvForAgent_MixedCaseOnWindows(t *testing.T) {
	env := []string{
		"nairi_api_key=secret_api_key",
		"Eksec_Api_Key=legacy_secret",
		"NOTION_API_KEY=CCASECRET_NOTION_API_KEY",
		"Path=C:\\Windows",
	}

	filtered := filterEnvForAgent(env, true)
	expected := []string{"NOTION_API_KEY=CCASECRET_NOTION_API_KEY", "Path=C:\\Windows"}
	if !slices.Equal(filtered, expected) {
		t.Errorf("Expected %v, got %v", expected, filtered)
	}

	// Unix env names are case-sensitive, so only exact names are blocked there.
	if got := filterEnvForAgent(env, false); len(got) != len(env) {
		t.Errorf("Expected all %d vars kept with case-sensitive names, got %v", len(env), got)
	}
}

func TestFilterEnvForAgent_LegacyEksecVars(t *testing.T) {
	env := []string{
		"PATH=/usr/bin",
		"EKSEC_API_KEY=secret_api_key",
		"EKSEC_WS_API_URL=wss://api.example.com",
		"HOME=/home/user",
	}

	filtered := FilterEnvForAgent(env)

	// Legacy EKSEC_* vars should also be blocked
	for _, e := range filtered {
		if strings.HasPrefix(e, "EKSEC_API_KEY=") || strings.HasPrefix(e, "EKSEC_WS_API_URL=") {
			t.Errorf("Legacy EKSEC var should be filtered out, but found: %s", e)
		}
	}

	// Verify count: 4 original - 2 blocked = 2 remaining
	if len(filtered) != 2 {
		t.Errorf("Expected 2 filtered vars, got %d", len(filtered))
	}
}

func TestFilterEnvForAgent_SessionTimeoutVars(t *testing.T) {
	// NAIRI_MAX_SESSION_MS and EKSEC_MAX_SESSION_MS are nairid-internal config
	// and must not leak into agent subprocess environments.
	env := []string{
		"PATH=/usr/bin",
		"NAIRI_MAX_SESSION_MS=3600000",
		"EKSEC_MAX_SESSION_MS=1800000",
		"HOME=/home/user",
	}

	filtered := FilterEnvForAgent(env)

	for _, e := range filtered {
		if strings.HasPrefix(e, "NAIRI_MAX_SESSION_MS=") {
			t.Errorf("NAIRI_MAX_SESSION_MS should be filtered out, but found: %s", e)
		}
		if strings.HasPrefix(e, "EKSEC_MAX_SESSION_MS=") {
			t.Errorf("EKSEC_MAX_SESSION_MS should be filtered out, but found: %s", e)
		}
	}

	// 4 original - 2 blocked = 2 remaining
	if len(filtered) != 2 {
		t.Errorf("Expected 2 filtered vars, got %d", len(filtered))
	}
}

func TestFilterEnvForAgent_EmptyEnv(t *testing.T) {
	filtered := FilterEnvForAgent([]string{})
	if len(filtered) != 0 {
		t.Errorf("Expected empty filtered env, got %d items", len(filtered))
	}
}

func TestBuildShellCommand(t *testing.T) {
	tests := []struct {
		name     string
		cmdName  string
		args     []string
		expected string
	}{
		{
			name:     "multiple args",
			cmdName:  "claude",
			args:     []string{"--model", "claude-3", "-p", "hello"},
			expected: "claude '--model' 'claude-3' '-p' 'hello'",
		},
		{
			name:     "args with single quotes",
			cmdName:  "claude",
			args:     []string{"-p", "Hello 'world'"},
			expected: "claude '-p' 'Hello '\\''world'\\'''",
		},
		{
			name:     "empty args",
			cmdName:  "claude",
			args:     []string{},
			expected: "claude",
		},
		{
			name:     "args with spaces",
			cmdName:  "claude",
			args:     []string{"-p", "hello world"},
			expected: "claude '-p' 'hello world'",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := buildShellCommand(tt.cmdName, tt.args)
			if result != tt.expected {
				t.Errorf("buildShellCommand(%q, %v) = %q, want %q",
					tt.cmdName, tt.args, result, tt.expected)
			}
		})
	}
}

func TestBuildAgentCommandWithContext_SelfHosted(t *testing.T) {
	// Save original value
	original := os.Getenv("AGENT_EXEC_USER")
	defer func() { _ = os.Setenv("AGENT_EXEC_USER", original) }()

	_ = os.Unsetenv("AGENT_EXEC_USER")
	cmd := BuildAgentCommandWithContext(context.Background(), "echo", "hello")

	// In self-hosted mode, should run the command directly
	if cmd.Args[0] != "echo" {
		t.Errorf("Expected echo command in self-hosted mode, got %v", cmd.Args)
	}

	// Check that blocked env vars are filtered
	for _, e := range cmd.Env {
		for blocked := range BlockedEnvVars {
			if strings.HasPrefix(e, blocked+"=") {
				t.Errorf("Blocked var %s should be filtered", blocked)
			}
		}
	}
}

func TestBuildAgentCommandWithEnv(t *testing.T) {
	t.Setenv("SERVER_PORT", "inherited")
	for _, user := range []string{"", "agentrunner"} {
		t.Setenv("AGENT_EXEC_USER", user)
		out, err := toolEnvironment(BuildAgentCommandWithEnv(context.Background(), []string{"SERVER_PORT=given"}, "env"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "SERVER_PORT=given\n") || strings.Contains(out, "inherited") {
			t.Errorf("user %q: the tool runs with %s", user, out)
		}
	}
}

// toolEnvironment runs a command built for env, without the sudo of managed mode.
func toolEnvironment(cmd *exec.Cmd) (string, error) {
	if cmd.Args[0] == "sudo" {
		cmd = exec.Command(cmd.Args[3], cmd.Args[4:]...)
	}
	out, err := cmd.Output()
	return string(out), err
}

func TestBuildAgentCommandWithContext_Managed(t *testing.T) {
	// Save original value
	original := os.Getenv("AGENT_EXEC_USER")
	defer func() { _ = os.Setenv("AGENT_EXEC_USER", original) }()

	_ = os.Setenv("AGENT_EXEC_USER", "agentrunner")
	cmd := BuildAgentCommandWithContext(context.Background(), "echo", "hello")

	// In managed mode, should use sudo
	if cmd.Args[0] != "sudo" {
		t.Errorf("Expected sudo command in managed mode, got %v", cmd.Args)
	}

	// Verify sudo arguments structure: sudo -u agentrunner bash -c '...'
	// That's 6 args: sudo, -u, agentrunner, bash, -c, <script>
	if len(cmd.Args) != 6 {
		t.Fatalf("Expected 6 args (sudo -u agentrunner bash -c <script>), got %d: %v", len(cmd.Args), cmd.Args)
	}

	expectedPrefix := []string{"sudo", "-u", "agentrunner", "bash", "-c"}
	for i, expected := range expectedPrefix {
		if cmd.Args[i] != expected {
			t.Errorf("Arg %d: expected %q, got %q", i, expected, cmd.Args[i])
		}
	}

	// The bash script (6th arg, index 5) should contain umask 002, env -i, HOME, and the command
	bashScript := cmd.Args[5]

	if !strings.HasPrefix(bashScript, "umask 002 && exec ") {
		t.Errorf("Bash script should start with 'umask 002 && exec ', got: %s", bashScript)
	}

	if !strings.Contains(bashScript, "env -i") {
		t.Error("Bash script should contain 'env -i'")
	}

	if !strings.Contains(bashScript, "HOME=/home/agentrunner") {
		t.Error("Bash script should contain HOME=/home/agentrunner")
	}

	if !strings.Contains(bashScript, "echo 'hello'") {
		t.Errorf("Bash script should contain the command 'echo 'hello'', got: %s", bashScript)
	}

	// cmd.Env should NOT be set in managed mode (env passed via 'env' command inside bash)
	if cmd.Env != nil {
		t.Error("cmd.Env should be nil in managed mode (env passed via 'env' command inside bash)")
	}
}

// unsetPushGuardVariable keeps a variable in the test runner's own environment out of these tests.
func unsetPushGuardVariable(t *testing.T) {
	t.Helper()
	t.Setenv(PushGuardVariable, "")
	if err := os.Unsetenv(PushGuardVariable); err != nil {
		t.Fatal(err)
	}
}

func setRepoMode(t *testing.T, isRepoMode bool) {
	t.Helper()
	original := repoMode.Load()
	SetRepoMode(isRepoMode)
	t.Cleanup(func() { SetRepoMode(original) })
}

func TestBuildAgentCommandWithContext_ManagedToolGetsDaemonGitConfig(t *testing.T) {
	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	setRepoMode(t, true)
	t.Setenv("NAIRI_API_KEY", "fake-key")
	stubGitIdentity(t, "nairi-ai", "agent@nairi.ai")

	toolEnv := runRepoCommandScript(t, BuildAgentCommandWithContext(context.Background(), "env"))
	daemonEnv := runRepoCommandScript(t, newRepoCommand("env"))
	want := map[string]string{
		"GIT_CONFIG_COUNT":   "3",
		"GIT_CONFIG_KEY_0":   "safe.directory",
		"GIT_CONFIG_VALUE_0": "*",
		"GIT_CONFIG_KEY_1":   "user.name",
		"GIT_CONFIG_VALUE_1": "nairi-ai",
		"GIT_CONFIG_KEY_2":   "user.email",
		"GIT_CONFIG_VALUE_2": "agent@nairi.ai",
	}
	for key, value := range want {
		if toolEnv[key] != value {
			t.Errorf("tool: %s = %q, want %q", key, toolEnv[key], value)
		}
		if daemonEnv[key] != toolEnv[key] {
			t.Errorf("%s differs between the tool's git and nairid's own git", key)
		}
	}
	if _, ok := toolEnv["NAIRI_API_KEY"]; ok {
		t.Error("NAIRI_API_KEY must not reach the tool")
	}
}

func TestBuildAgentCommandWithContext_EveryManagedToolGetsGitConfig(t *testing.T) {
	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	setRepoMode(t, true)
	stubGitIdentity(t, "nairi-ai", "agent@nairi.ai")

	for _, name := range []string{"claude", "codex", "opencode"} {
		script := BuildAgentCommandWithContext(context.Background(), name, "-p", "hi").Args[5]
		for _, entry := range []string{"'GIT_CONFIG_COUNT=3'", "'GIT_CONFIG_KEY_0=safe.directory'", "'GIT_CONFIG_VALUE_1=nairi-ai'", "'GIT_CONFIG_VALUE_2=agent@nairi.ai'"} {
			if !strings.Contains(script, entry) {
				t.Errorf("%s: script lacks %s", name, entry)
			}
		}
	}
}

func TestBuildAgentCommandWithContext_ManagedWithoutDaemonIdentityPassesSafeDirectoryOnly(t *testing.T) {
	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	setRepoMode(t, true)
	stubGitIdentity(t, "", "")

	env := runRepoCommandScript(t, BuildAgentCommandWithContext(context.Background(), "env"))
	if env["GIT_CONFIG_COUNT"] != "1" || env["GIT_CONFIG_KEY_0"] != "safe.directory" || env["GIT_CONFIG_VALUE_0"] != "*" {
		t.Errorf("want only safe.directory=*, got count %q, key %q", env["GIT_CONFIG_COUNT"], env["GIT_CONFIG_KEY_0"])
	}
	if _, ok := env["GIT_CONFIG_KEY_1"]; ok {
		t.Error("no identity should be passed when nairid has none")
	}
}

func TestBuildAgentCommandWithContext_SelfHostedGetsNoGitConfig(t *testing.T) {
	t.Setenv("AGENT_EXEC_USER", "")
	setRepoMode(t, true)
	stubGitIdentity(t, "nairi-ai", "agent@nairi.ai")
	t.Setenv("npm_config_audit", "false")

	for _, name := range []string{"codex", "opencode"} {
		cmd := BuildAgentCommandWithContext(context.Background(), name, "-p", "hi")
		want := append(InjectProxyEnv(FilterEnvForAgent(os.Environ())), PushGuardVariable+"=1")
		if !slices.Equal(cmd.Env, want) {
			t.Errorf("%s: a self-hosted tool's env should be the daemon's filtered env plus the push guard", name)
		}
	}
}

func TestBuildAgentCommandWithContext_OnlyOpenCodeRunsWithoutTheNpmAudit(t *testing.T) {
	const off = "npm_config_audit=false"
	t.Setenv("npm_config_audit", "")
	if err := os.Unsetenv("npm_config_audit"); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"claude", "codex", "opencode"} {
		want := name == "opencode"
		t.Setenv("AGENT_EXEC_USER", "")
		if got := slices.Contains(BuildAgentCommandWithContext(context.Background(), name).Env, off); got != want {
			t.Errorf("self-hosted %s: audit off = %t, want %t", name, got, want)
		}
		t.Setenv("AGENT_EXEC_USER", "agentrunner")
		script := BuildAgentCommandWithContext(context.Background(), name).Args[5]
		if got := strings.Contains(script, "'"+off+"'"); got != want {
			t.Errorf("hosted %s: audit off = %t, want %t", name, got, want)
		}
	}

	t.Setenv("AGENT_EXEC_USER", "")
	t.Setenv("NPM_CONFIG_AUDIT", "true")
	if slices.Contains(BuildAgentCommandWithContext(context.Background(), "opencode").Env, off) {
		t.Error("the operator's own audit setting was overridden")
	}
}

func TestBuildAgentCommandWithContext_EveryToolOfAnAgentWithARepoGetsThePushGuardVariable(t *testing.T) {
	setRepoMode(t, true)
	stubGitIdentity(t, "nairi-ai", "agent@nairi.ai")
	tools := []string{"claude", "codex", "opencode"}

	t.Setenv("AGENT_EXEC_USER", "")
	for _, name := range tools {
		if !slices.Contains(BuildAgentCommandWithContext(context.Background(), name).Env, PushGuardVariable+"=1") {
			t.Errorf("self-hosted %s: env lacks %s=1", name, PushGuardVariable)
		}
	}

	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	for _, name := range tools {
		script := BuildAgentCommandWithContext(context.Background(), name).Args[5]
		if !strings.Contains(script, "'"+PushGuardVariable+"=1'") {
			t.Errorf("hosted %s: env lacks %s=1", name, PushGuardVariable)
		}
	}
	if runRepoCommandScript(t, BuildAgentCommandWithContext(context.Background(), "env"))[PushGuardVariable] != "1" {
		t.Errorf("hosted: the tool's process does not see %s=1", PushGuardVariable)
	}
}

func TestNewRepoCommand_NairidsOwnGitGetsNoPushGuardVariable(t *testing.T) {
	unsetPushGuardVariable(t)
	setRepoMode(t, true)
	stubGitIdentity(t, "nairi-ai", "agent@nairi.ai")

	t.Setenv("AGENT_EXEC_USER", "")
	output, err := newRepoCommand("env").Output()
	if err != nil || strings.Contains(string(output), PushGuardVariable) {
		t.Errorf("self-hosted: nairid's own git sees the push guard (err %v)", err)
	}

	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	if _, ok := runRepoCommandScript(t, newRepoCommand("env"))[PushGuardVariable]; ok {
		t.Errorf("hosted: nairid's own git sees %s", PushGuardVariable)
	}
}

func TestBuildAgentCommandWithContext_AnAgentWithNoRepoGetsNoPushGuardVariable(t *testing.T) {
	unsetPushGuardVariable(t)
	setRepoMode(t, false)
	t.Setenv("AGENT_EXEC_USER", "")

	for _, name := range []string{"claude", "codex", "opencode"} {
		for _, entry := range BuildAgentCommandWithContext(context.Background(), name, "-p", "hi").Env {
			if strings.HasPrefix(entry, PushGuardVariable+"=") {
				t.Errorf("%s: an agent with no repo got %s", name, entry)
			}
		}
	}
}

func TestBuildAgentCommandWithContext_UserToolFolders(t *testing.T) {
	const (
		imagePath   = "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
		managedPath = imagePath + ":/opt/tools/bin:/home/agentrunner/.local/bin:/home/agentrunner/go/bin:/home/agentrunner/.bun/bin" +
			":/home/agentrunner/.cargo/bin:/home/agentrunner/bin"
	)
	setRepoMode(t, false)
	unsetNpmPrefix(t)
	t.Setenv("PATH", strings.TrimPrefix(imagePath, "PATH="))

	for _, name := range []string{"claude", "codex", "opencode"} {
		t.Setenv("AGENT_EXEC_USER", "agentrunner")
		managed := BuildAgentCommandWithContext(context.Background(), name).Args[5]
		for _, want := range []string{managedPath, "NPM_CONFIG_PREFIX=/home/agentrunner/.local"} {
			if !strings.Contains(managed, " "+shellQuote(want)+" ") {
				t.Errorf("%s: want %s in %s", name, want, managed)
			}
		}

		t.Setenv("AGENT_EXEC_USER", "")
		selfHosted := BuildAgentCommandWithContext(context.Background(), name).Env
		if !slices.Contains(selfHosted, imagePath) {
			t.Errorf("%s: a self-hosted agent should keep the PATH it has", name)
		}
		for _, entry := range selfHosted {
			if strings.HasPrefix(entry, "NPM_CONFIG_PREFIX=") {
				t.Errorf("%s: a self-hosted agent got %s", name, entry)
			}
		}
	}
	if got := "PATH=" + os.Getenv("PATH"); got != imagePath {
		t.Errorf("nairid's own PATH changed to %s", got)
	}
}

func TestBuildAgentCommandWithContext_KeepsTheNpmPrefixTheOperatorSet(t *testing.T) {
	unsetNpmPrefix(t)
	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	t.Setenv("npm_config_prefix", "/opt/npm")

	script := BuildAgentCommandWithContext(context.Background(), "claude").Args[5]
	if !strings.Contains(script, "'npm_config_prefix=/opt/npm'") || strings.Contains(script, "NPM_CONFIG_PREFIX=") {
		t.Errorf("want only the operator's npm prefix in %s", script)
	}
}

// unsetNpmPrefix keeps the test runner's own npm prefix out of these tests.
func unsetNpmPrefix(t *testing.T) {
	t.Helper()
	for _, name := range []string{"NPM_CONFIG_PREFIX", "npm_config_prefix"} {
		t.Setenv(name, "")
		_ = os.Unsetenv(name)
	}
}

func TestBuildAgentCommandWithContext_ManagedWithoutRepoGetsTheEnvItHadBefore(t *testing.T) {
	t.Setenv("npm_config_audit", "false")
	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	setRepoMode(t, false)
	stubGitIdentity(t, "nairi-ai", "agent@nairi.ai")

	for _, name := range []string{"claude", "codex", "opencode"} {
		env := InjectProxyEnv(FilterEnvForAgent(os.Environ()))
		if name == "claude" {
			env = append(env, "ENABLE_CLAUDEAI_MCP_SERVERS=false")
		}
		quoted := []string{"env", "-i"}
		for _, entry := range withUserToolFolders(UpdateHomeForUser(env, "agentrunner"), "agentrunner") {
			quoted = append(quoted, shellQuote(entry))
		}
		before := "umask 002 && exec " + strings.Join(quoted, " ") + " " + buildShellCommand(name, []string{"-p", "hi"})

		if BuildAgentCommandWithContext(context.Background(), name, "-p", "hi").Args[5] != before {
			t.Errorf("%s: a hosted agent with no repo should get exactly the env it had before", name)
		}
	}
}

// The tool's git, as the agent user, meets a repo owned by nairid's user and a repo config the agent may have set.
func TestBuildAgentCommandWithContext_ManagedToolCommitsAsDaemonOverRepoConfig(t *testing.T) {
	repo := t.TempDir()
	isolated := append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.name", "Someone Else"},
		{"config", "user.email", "someone@example.invalid"},
	} {
		setup := exec.Command("git", append([]string{"-C", repo}, args...)...)
		setup.Env = isolated
		if out, err := setup.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}

	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_TEST_ASSUME_DIFFERENT_OWNER", "1")
	stubGitIdentity(t, "nairi-ai", "agent@nairi.ai")
	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	setRepoMode(t, true)

	if out, err := exec.Command("git", "-C", repo, "status").CombinedOutput(); err == nil || !strings.Contains(string(out), "dubious ownership") {
		t.Fatalf("without the settings git should refuse the repo, got err %v: %s", err, out)
	}

	runAsTool := func(args ...string) string {
		cmd := BuildAgentCommandWithContext(context.Background(), "git", append([]string{"-C", repo}, args...)...)
		out, err := exec.Command("bash", "-c", cmd.Args[len(cmd.Args)-1]).CombinedOutput()
		if err != nil {
			t.Fatalf("the tool's git %v failed: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runAsTool("commit", "--allow-empty", "-q", "-m", "agent commit")
	if author := runAsTool("log", "-1", "--format=%an <%ae>"); author != "nairi-ai <agent@nairi.ai>" {
		t.Errorf("author = %q, want nairi-ai <agent@nairi.ai>", author)
	}
}

func setOwnGitConfigEnv(t *testing.T, vars map[string]string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	for _, name := range []string{"COUNT", "KEY_0", "VALUE_0", "KEY_1", "VALUE_1"} {
		t.Setenv("GIT_CONFIG_"+name, "")
		_ = os.Unsetenv("GIT_CONFIG_" + name)
	}
	for name, value := range vars {
		t.Setenv(name, value)
	}
}

func gitConfigAsTool(t *testing.T, key string) string {
	t.Helper()
	cmd := BuildAgentCommandWithContext(context.Background(), "git", "config", "--get", key)
	run := exec.Command("bash", "-c", cmd.Args[len(cmd.Args)-1])
	run.Dir = t.TempDir()
	out, err := run.CombinedOutput()
	if err != nil {
		t.Fatalf("the tool's git config --get %s failed: %v: %s", key, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestBuildAgentCommandWithContext_ManagedToolKeepsItsOwnGitConfigEntries(t *testing.T) {
	setOwnGitConfigEnv(t, map[string]string{
		"GIT_CONFIG_COUNT":   "2",
		"GIT_CONFIG_KEY_0":   "user.name",
		"GIT_CONFIG_VALUE_0": "Someone Else",
		"GIT_CONFIG_KEY_1":   "alias.hi",
		"GIT_CONFIG_VALUE_1": "status",
	})
	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	setRepoMode(t, true)
	stubGitIdentity(t, "nairi-ai", "agent@nairi.ai")

	env := runRepoCommandScript(t, BuildAgentCommandWithContext(context.Background(), "env"))
	count, ownKey, nairidKey := env["GIT_CONFIG_COUNT"], env["GIT_CONFIG_KEY_1"], env["GIT_CONFIG_KEY_2"]
	if count != "5" || ownKey != "alias.hi" || nairidKey != "safe.directory" {
		t.Errorf("want the 2 own entries, then nairid's 3; got count %q, key 1 %q, key 2 %q", count, ownKey, nairidKey)
	}
	for key, want := range map[string]string{"alias.hi": "status", "user.name": "nairi-ai", "safe.directory": "*"} {
		if got := gitConfigAsTool(t, key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

func TestBuildAgentCommandWithContext_ManagedToolReplacesABrokenGitConfigSet(t *testing.T) {
	for name, vars := range map[string]map[string]string{
		"a count that is not a number": {
			"GIT_CONFIG_COUNT": "two", "GIT_CONFIG_KEY_0": "alias.hi", "GIT_CONFIG_VALUE_0": "status",
		},
		"a count with a missing entry": {
			"GIT_CONFIG_COUNT": "2", "GIT_CONFIG_KEY_0": "alias.hi", "GIT_CONFIG_VALUE_0": "status",
		},
		"a key with no value": {"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "alias.hi"},
	} {
		t.Run(name, func(t *testing.T) {
			setOwnGitConfigEnv(t, vars)
			if out, err := exec.Command("git", "config", "--list").CombinedOutput(); err == nil {
				t.Fatalf("git should reject this set on its own, got: %s", out)
			}
			t.Setenv("AGENT_EXEC_USER", "agentrunner")
			setRepoMode(t, true)
			stubGitIdentity(t, "nairi-ai", "agent@nairi.ai")

			env := runRepoCommandScript(t, BuildAgentCommandWithContext(context.Background(), "env"))
			if count, key := env["GIT_CONFIG_COUNT"], env["GIT_CONFIG_KEY_0"]; count != "3" || key != "safe.directory" {
				t.Errorf("want nairid's 3 entries only; got count %q, key 0 %q", count, key)
			}
			if got := gitConfigAsTool(t, "user.name"); got != "nairi-ai" {
				t.Errorf("user.name = %q, want nairi-ai", got)
			}
		})
	}
}

func TestBuildAgentCommandWithContext_DisablesClaudeAIConnectors_SelfHosted(t *testing.T) {
	original := os.Getenv("AGENT_EXEC_USER")
	defer func() { _ = os.Setenv("AGENT_EXEC_USER", original) }()
	_ = os.Unsetenv("AGENT_EXEC_USER")

	cmd := BuildAgentCommandWithContext(context.Background(), "claude", "-p", "hi")

	found := false
	for _, e := range cmd.Env {
		if e == "ENABLE_CLAUDEAI_MCP_SERVERS=false" {
			found = true
		}
	}
	if !found {
		t.Errorf("Expected ENABLE_CLAUDEAI_MCP_SERVERS=false in env for a claude command, got: %v", cmd.Env)
	}
}

func TestBuildAgentCommandWithContext_DisablesClaudeAIConnectors_Managed(t *testing.T) {
	original := os.Getenv("AGENT_EXEC_USER")
	defer func() { _ = os.Setenv("AGENT_EXEC_USER", original) }()
	_ = os.Setenv("AGENT_EXEC_USER", "agentrunner")

	cmd := BuildAgentCommandWithContext(context.Background(), "claude", "-p", "hi")

	bashScript := cmd.Args[5]
	if !strings.Contains(bashScript, "ENABLE_CLAUDEAI_MCP_SERVERS=false") {
		t.Errorf("Expected ENABLE_CLAUDEAI_MCP_SERVERS=false in the managed bash script, got: %s", bashScript)
	}
}

func TestBuildAgentCommandWithContext_OtherAgentsDoNotGetClaudeAIVar(t *testing.T) {
	original := os.Getenv("AGENT_EXEC_USER")
	defer func() { _ = os.Setenv("AGENT_EXEC_USER", original) }()
	_ = os.Unsetenv("AGENT_EXEC_USER")

	for _, name := range []string{"codex", "opencode"} {
		cmd := BuildAgentCommandWithContext(context.Background(), name, "-p", "hi")
		if slices.Contains(cmd.Env, "ENABLE_CLAUDEAI_MCP_SERVERS=false") {
			t.Errorf("%s should not get the claude-only ENABLE_CLAUDEAI_MCP_SERVERS var, got: %v", name, cmd.Env)
		}
	}
}

func TestUpdateHomeForUser(t *testing.T) {
	env := []string{
		"PATH=/usr/bin",
		"HOME=/home/nairid",
		"USER=nairid",
	}

	result := UpdateHomeForUser(env, "agentrunner")

	// Should have same number of vars
	if len(result) != len(env) {
		t.Errorf("Expected %d vars, got %d", len(env), len(result))
	}

	// HOME should be updated
	hasNewHome := false
	hasOldHome := false
	for _, e := range result {
		if e == "HOME=/home/agentrunner" {
			hasNewHome = true
		}
		if e == "HOME=/home/nairid" {
			hasOldHome = true
		}
	}

	if !hasNewHome {
		t.Error("HOME should be set to /home/agentrunner")
	}
	if hasOldHome {
		t.Error("Old HOME value should be replaced")
	}
}

func TestUpdateHomeForUser_NoHomeInEnv(t *testing.T) {
	// Test case where HOME is not in the environment at all
	env := []string{
		"PATH=/usr/bin",
		"USER=nairid",
	}

	result := UpdateHomeForUser(env, "agentrunner")

	// Should have one more var (HOME added)
	if len(result) != len(env)+1 {
		t.Errorf("Expected %d vars (HOME added), got %d", len(env)+1, len(result))
	}

	// HOME should be set
	hasNewHome := false
	for _, e := range result {
		if e == "HOME=/home/agentrunner" {
			hasNewHome = true
		}
	}

	if !hasNewHome {
		t.Error("HOME should be added as /home/agentrunner when not present in env")
	}
}

func TestInjectProxyEnv_NoProxy(t *testing.T) {
	// Save original value
	original := os.Getenv("AGENT_HTTP_PROXY")
	defer func() { _ = os.Setenv("AGENT_HTTP_PROXY", original) }()

	_ = os.Unsetenv("AGENT_HTTP_PROXY")

	env := []string{"PATH=/usr/bin", "HOME=/home/user"}
	result := InjectProxyEnv(env)

	// Should return unchanged when no proxy configured
	if len(result) != len(env) {
		t.Errorf("Expected %d vars, got %d", len(env), len(result))
	}
}

func TestInjectProxyEnv_WithProxy(t *testing.T) {
	// Save original value
	original := os.Getenv("AGENT_HTTP_PROXY")
	defer func() { _ = os.Setenv("AGENT_HTTP_PROXY", original) }()

	_ = os.Setenv("AGENT_HTTP_PROXY", "http://proxy:8080")

	env := []string{"PATH=/usr/bin", "HOME=/home/user"}
	result := InjectProxyEnv(env)

	// Should add HTTP_PROXY, http_proxy, HTTPS_PROXY, https_proxy plus the
	// always-present loopback NO_PROXY, no_proxy.
	expectedLen := len(env) + 6
	if len(result) != expectedLen {
		t.Errorf("Expected %d vars, got %d: %v", expectedLen, len(result), result)
	}

	// Check that proxy vars are present
	hasHTTPProxy := false
	hasHTTPSProxy := false
	hasLowerHTTPProxy := false
	hasLowerHTTPSProxy := false
	hasLoopbackNoProxy := false

	for _, e := range result {
		switch {
		case strings.HasPrefix(e, "HTTP_PROXY=http://proxy:8080"):
			hasHTTPProxy = true
		case strings.HasPrefix(e, "HTTPS_PROXY=http://proxy:8080"):
			hasHTTPSProxy = true
		case strings.HasPrefix(e, "http_proxy=http://proxy:8080"):
			hasLowerHTTPProxy = true
		case strings.HasPrefix(e, "https_proxy=http://proxy:8080"):
			hasLowerHTTPSProxy = true
		case strings.HasPrefix(e, "NO_PROXY=") &&
			strings.Contains(e, "localhost") &&
			strings.Contains(e, "127.0.0.1") &&
			strings.Contains(e, "::1"):
			hasLoopbackNoProxy = true
		}
	}

	if !hasHTTPProxy {
		t.Error("HTTP_PROXY not found in result")
	}
	if !hasHTTPSProxy {
		t.Error("HTTPS_PROXY not found in result")
	}
	if !hasLowerHTTPProxy {
		t.Error("http_proxy not found in result")
	}
	if !hasLowerHTTPSProxy {
		t.Error("https_proxy not found in result")
	}
	if !hasLoopbackNoProxy {
		t.Error("NO_PROXY with loopback (localhost,127.0.0.1,::1) not found in result")
	}
}

func TestInjectProxyEnv_DoesNotOverride(t *testing.T) {
	// Save original value
	original := os.Getenv("AGENT_HTTP_PROXY")
	defer func() { _ = os.Setenv("AGENT_HTTP_PROXY", original) }()

	_ = os.Setenv("AGENT_HTTP_PROXY", "http://proxy:8080")

	// Env already has proxy vars but no NO_PROXY
	env := []string{
		"PATH=/usr/bin",
		"HTTP_PROXY=http://existing:3128",
		"HTTPS_PROXY=http://existing:3128",
	}
	result := InjectProxyEnv(env)

	// Existing HTTP_PROXY/HTTPS_PROXY must not be overridden, but loopback
	// NO_PROXY/no_proxy are still added (env had no NO_PROXY).
	if len(result) != len(env)+2 {
		t.Errorf("Expected %d vars (loopback NO_PROXY added), got %d: %v", len(env)+2, len(result), result)
	}

	// Verify existing proxy values are preserved
	for _, e := range result {
		if strings.HasPrefix(e, "HTTP_PROXY=") && e != "HTTP_PROXY=http://existing:3128" {
			t.Errorf("HTTP_PROXY was overridden: %s", e)
		}
		if strings.HasPrefix(e, "HTTPS_PROXY=") && e != "HTTPS_PROXY=http://existing:3128" {
			t.Errorf("HTTPS_PROXY was overridden: %s", e)
		}
	}
}

func TestBuildAgentCommandWithContextAndWorkDir(t *testing.T) {
	// Save original value
	original := os.Getenv("AGENT_EXEC_USER")
	defer func() { _ = os.Setenv("AGENT_EXEC_USER", original) }()

	_ = os.Unsetenv("AGENT_EXEC_USER")

	workDir := "/tmp/test-workdir"
	cmd := BuildAgentCommandWithContextAndWorkDir(context.Background(), workDir, "echo", "hello")

	// Should set working directory
	if cmd.Dir != workDir {
		t.Errorf("Expected cmd.Dir to be %q, got %q", workDir, cmd.Dir)
	}

	// Should still have the correct command
	if cmd.Args[0] != "echo" {
		t.Errorf("Expected command 'echo', got %v", cmd.Args)
	}
}

func TestBuildAgentCommandWithContextAndWorkDir_EmptyWorkDir(t *testing.T) {
	// Save original value
	original := os.Getenv("AGENT_EXEC_USER")
	defer func() { _ = os.Setenv("AGENT_EXEC_USER", original) }()

	_ = os.Unsetenv("AGENT_EXEC_USER")

	// Empty workDir should not set Dir
	cmd := BuildAgentCommandWithContextAndWorkDir(context.Background(), "", "echo", "hello")

	if cmd.Dir != "" {
		t.Errorf("Expected cmd.Dir to be empty when workDir is empty, got %q", cmd.Dir)
	}
}

func TestBuildAgentCommandWithContextAndWorkDir_Managed(t *testing.T) {
	// Save original value
	original := os.Getenv("AGENT_EXEC_USER")
	defer func() { _ = os.Setenv("AGENT_EXEC_USER", original) }()

	_ = os.Setenv("AGENT_EXEC_USER", "agentrunner")

	workDir := "/tmp/test-workdir"
	cmd := BuildAgentCommandWithContextAndWorkDir(context.Background(), workDir, "echo", "hello")

	// In managed mode, should use sudo
	if cmd.Args[0] != "sudo" {
		t.Errorf("Expected sudo command in managed mode, got %v", cmd.Args)
	}

	// Should still set working directory
	if cmd.Dir != workDir {
		t.Errorf("Expected cmd.Dir to be %q in managed mode, got %q", workDir, cmd.Dir)
	}
}

func TestInjectProxyEnv_NoProxyBypassesLoopback(t *testing.T) {
	origHTTPProxy := os.Getenv("AGENT_HTTP_PROXY")
	defer func() { _ = os.Setenv("AGENT_HTTP_PROXY", origHTTPProxy) }()
	_ = os.Setenv("AGENT_HTTP_PROXY", "http://proxy:8080")

	result := InjectProxyEnv([]string{"PATH=/usr/bin", "HOME=/home/user"})

	// Agent CLIs (e.g. OpenCode v2) must reach their own local background server.
	for _, name := range []string{"NO_PROXY", "no_proxy"} {
		if !slices.Contains(result, name+"=localhost,127.0.0.1,::1") {
			t.Errorf("%s with loopback hosts not found in %v", name, result)
		}
	}
}
func TestBuildAgentCommandWithContext_InjectsProxy(t *testing.T) {
	// Save original values
	origUser := os.Getenv("AGENT_EXEC_USER")
	origProxy := os.Getenv("AGENT_HTTP_PROXY")
	defer func() {
		_ = os.Setenv("AGENT_EXEC_USER", origUser)
		_ = os.Setenv("AGENT_HTTP_PROXY", origProxy)
	}()

	_ = os.Unsetenv("AGENT_EXEC_USER")
	_ = os.Setenv("AGENT_HTTP_PROXY", "http://secret-proxy:8080")

	cmd := BuildAgentCommandWithContext(context.Background(), "echo", "hello")

	// Check that proxy vars are in the command's environment
	hasHTTPProxy := false
	hasHTTPSProxy := false

	for _, e := range cmd.Env {
		if strings.HasPrefix(e, "HTTP_PROXY=http://secret-proxy:8080") {
			hasHTTPProxy = true
		}
		if strings.HasPrefix(e, "HTTPS_PROXY=http://secret-proxy:8080") {
			hasHTTPSProxy = true
		}
	}

	if !hasHTTPProxy {
		t.Error("HTTP_PROXY not injected into command environment")
	}
	if !hasHTTPSProxy {
		t.Error("HTTPS_PROXY not injected into command environment")
	}
}

func TestConfigureProcessGroup_SelfHosted(t *testing.T) {
	original := os.Getenv("AGENT_EXEC_USER")
	defer func() { _ = os.Setenv("AGENT_EXEC_USER", original) }()

	_ = os.Unsetenv("AGENT_EXEC_USER")
	cmd := BuildAgentCommandWithContext(context.Background(), "echo", "hello")

	// Should have SysProcAttr with Setpgid
	if cmd.SysProcAttr == nil {
		t.Fatal("SysProcAttr should be set")
	}
	if !cmd.SysProcAttr.Setpgid {
		t.Error("Setpgid should be true")
	}

	// Should have Cancel function
	if cmd.Cancel == nil {
		t.Error("Cancel function should be set")
	}

	// Should have WaitDelay
	if cmd.WaitDelay != WaitDelayAfterCancel {
		t.Errorf("WaitDelay = %v, want %v", cmd.WaitDelay, WaitDelayAfterCancel)
	}
}

func TestConfigureProcessGroup_Managed(t *testing.T) {
	original := os.Getenv("AGENT_EXEC_USER")
	defer func() { _ = os.Setenv("AGENT_EXEC_USER", original) }()

	_ = os.Setenv("AGENT_EXEC_USER", "agentrunner")
	cmd := BuildAgentCommandWithContext(context.Background(), "echo", "hello")

	// Should have SysProcAttr with Setpgid
	if cmd.SysProcAttr == nil {
		t.Fatal("SysProcAttr should be set")
	}
	if !cmd.SysProcAttr.Setpgid {
		t.Error("Setpgid should be true")
	}

	// Should have Cancel function
	if cmd.Cancel == nil {
		t.Error("Cancel function should be set")
	}

	// Should have WaitDelay
	if cmd.WaitDelay != WaitDelayAfterCancel {
		t.Errorf("WaitDelay = %v, want %v", cmd.WaitDelay, WaitDelayAfterCancel)
	}
}

func TestProcessGroupKill_KillsChildProcesses(t *testing.T) {
	shortStopLadder(t)

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	// A background job of a non-interactive shell ignores SIGINT, so only the
	// SIGTERM step of the ladder ends the sleep.
	cmd := BuildAgentCommandWithContext(ctx, "sh", "-c", "sleep 300 & wait")

	err := cmd.Start()
	if err != nil {
		t.Fatalf("failed to start command: %v", err)
	}

	pgid := cmd.Process.Pid

	// Wait for the process to be killed by context timeout
	_ = cmd.Wait()

	deadline := time.Now().Add(2 * time.Second)
	for syscall.Kill(-pgid, 0) == nil {
		if time.Now().After(deadline) {
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			t.Fatal("process group should be dead after context cancellation, but it's still alive")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestSessionTimeout(t *testing.T) {
	// Snapshot and restore both env vars around every subtest.
	origNairi := os.Getenv("NAIRI_MAX_SESSION_MS")
	origEksec := os.Getenv("EKSEC_MAX_SESSION_MS")
	defer func() {
		_ = os.Setenv("NAIRI_MAX_SESSION_MS", origNairi)
		_ = os.Setenv("EKSEC_MAX_SESSION_MS", origEksec)
	}()

	tests := []struct {
		name     string
		nairi    string // value to set; empty means unset
		eksec    string
		expected time.Duration
	}{
		{"unset falls back to default", "", "", DefaultSessionTimeout},
		{"NAIRI_MAX_SESSION_MS honored", "7200000", "", 2 * time.Hour},
		{"EKSEC_MAX_SESSION_MS honored as legacy", "", "1800000", 30 * time.Minute},
		{"NAIRI takes precedence over EKSEC", "10800000", "1800000", 3 * time.Hour},
		{"invalid value falls back to default", "not-a-number", "", DefaultSessionTimeout},
		{"zero falls back to default", "0", "", DefaultSessionTimeout},
		{"negative falls back to default", "-1000", "", DefaultSessionTimeout},
		{"small value (1 second) accepted", "1000", "", 1 * time.Second},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.nairi == "" {
				_ = os.Unsetenv("NAIRI_MAX_SESSION_MS")
			} else {
				_ = os.Setenv("NAIRI_MAX_SESSION_MS", tt.nairi)
			}
			if tt.eksec == "" {
				_ = os.Unsetenv("EKSEC_MAX_SESSION_MS")
			} else {
				_ = os.Setenv("EKSEC_MAX_SESSION_MS", tt.eksec)
			}

			got := SessionTimeout()
			if got != tt.expected {
				t.Errorf("SessionTimeout() = %s, want %s", got, tt.expected)
			}
		})
	}
}
