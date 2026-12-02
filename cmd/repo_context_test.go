package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"nairid/clients"
)

func isolateRepoContextTest(t *testing.T) {
	t.Helper()
	t.Setenv("AGENT_EXEC_USER", "")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Cleanup(func() { clients.SetRepoMode(false) })
}

// hostedToolGetsGitSettings only builds the hosted tool's command; nothing runs as another user.
func hostedToolGetsGitSettings(t *testing.T) bool {
	t.Helper()
	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	cmd := clients.BuildAgentCommandWithContext(context.Background(), "claude")
	return strings.Contains(cmd.Args[len(cmd.Args)-1], "=safe.directory'")
}

func TestResolveRepositoryContext_RepoFlagGivesTheHostedToolGitSettings(t *testing.T) {
	isolateRepoContextTest(t)

	repoContext, err := resolveRepositoryContext(t.TempDir(), clients.NewGitClient())
	if err != nil {
		t.Fatal(err)
	}
	if !repoContext.IsRepoMode || !hostedToolGetsGitSettings(t) {
		t.Error("a repo given with --repo should give the hosted tool nairid's git settings")
	}
}

// A hosted agent with no repo whose tool ran git init in its working folder before this start.
func TestResolveRepositoryContext_AutoDetectedRepoGivesTheHostedToolNoGitSettings(t *testing.T) {
	isolateRepoContextTest(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	t.Chdir(dir)
	clients.SetRepoMode(true)

	repoContext, err := resolveRepositoryContext("", clients.NewGitClient())
	if err != nil {
		t.Fatal(err)
	}
	if !repoContext.IsRepoMode {
		t.Fatal("the folder should be auto-detected as a repo")
	}
	if hostedToolGetsGitSettings(t) {
		t.Error("an auto-detected repo should give the hosted tool nothing new about git")
	}
}
