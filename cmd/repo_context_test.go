package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"nairid/clients"
	claudeclient "nairid/clients/claude"
	"nairid/internal/testsupport"
)

func isolateRepoContextTest(t *testing.T, agentExecUser string) {
	t.Helper()
	t.Setenv("AGENT_EXEC_USER", agentExecUser)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Cleanup(func() { clients.SetRepoMode(false) })
	if agentExecUser != "" {
		installFakeSudo(t)
	}
}

// installFakeSudo lets a hosted start run its repo git here: it drops "-n -u <user>" and runs the rest.
func installFakeSudo(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n[ \"$1\" = -n ] && shift\n[ \"$1\" = -u ] || exit 97\nshift 2\nexec \"$@\"\n"
	testsupport.WriteScript(t, filepath.Join(dir, "sudo"), script)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// startFolder makes the folder nairid starts in, as a git repository when gitInit is set.
func startFolder(t *testing.T, gitInit bool) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if gitInit {
		if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
			t.Fatalf("git init: %v: %s", err, out)
		}
	}
	t.Chdir(dir)
	return dir
}

// hostedToolGetsGitSettings only builds the hosted tool's command; nothing runs as another user.
func hostedToolGetsGitSettings(t *testing.T) bool {
	t.Helper()
	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	cmd := clients.BuildAgentCommandWithContext(context.Background(), "claude")
	return strings.Contains(cmd.Args[len(cmd.Args)-1], "=safe.directory'")
}

func TestResolveRepositoryContext_RepoModeMeansTheAgentWorksOnARepository(t *testing.T) {
	cases := []struct {
		name          string
		agentExecUser string
		repoFlag      bool
		folderIsRepo  bool
		want          bool
	}{
		{"self-hosted in a repo folder without --repo", "", false, true, true},
		{"self-hosted with no repository", "", false, false, false},
		{"hosted with --repo", "agentrunner", true, false, true},
		{"hosted without --repo in a folder its tool ran git init in", "agentrunner", false, true, false},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			isolateRepoContextTest(t, tt.agentExecUser)
			dir := startFolder(t, tt.folderIsRepo)
			repoPath := ""
			if tt.repoFlag {
				repoPath = dir
			}
			clients.SetRepoMode(!tt.want)

			repoContext, err := resolveRepositoryContext(repoPath, clients.NewGitClient())
			if err != nil {
				t.Fatal(err)
			}
			if repoContext.IsRepoMode != (tt.repoFlag || tt.folderIsRepo) {
				t.Fatalf("nairid found a repository: %v, want %v", repoContext.IsRepoMode, tt.repoFlag || tt.folderIsRepo)
			}

			if got := clients.IsRepoMode(); got != tt.want {
				t.Errorf("repo mode %v, want %v", got, tt.want)
			}
		})
	}
}

func TestResolveRepositoryContext_RepoFlagGivesTheHostedToolGitSettings(t *testing.T) {
	isolateRepoContextTest(t, "agentrunner")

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
	isolateRepoContextTest(t, "agentrunner")
	startFolder(t, true)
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

// The dashboard's start command for a self-hosted agent: nairid run in the repository folder, with no --repo.
func TestResolveRepositoryContext_SelfHostedRepoFolderGivesClaudeTheNoAttributionSettings(t *testing.T) {
	isolateRepoContextTest(t, "")
	startFolder(t, true)
	fakeDir := t.TempDir()
	argsFile := filepath.Join(fakeDir, "args")
	script := "#!/bin/sh\nif [ \"$1\" = --version ]; then echo '2.1.334 (Claude Code)'; exit; fi\n" +
		"for a in \"$@\"; do printf '%s\\n' \"$a\"; done > \"$CLAUDE_ARGS_FILE\"\n"
	testsupport.WriteScript(t, filepath.Join(fakeDir, "claude"), script)
	t.Setenv("PATH", fakeDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CLAUDE_ARGS_FILE", argsFile)

	if _, err := resolveRepositoryContext("", clients.NewGitClient()); err != nil {
		t.Fatal(err)
	}
	if _, err := claudeclient.NewClaudeClient("acceptEdits", nil).StartNewSession(context.Background(), "add a test", nil, nil); err != nil {
		t.Fatal(err)
	}

	args, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("claude was not started: %v", err)
	}
	want := "\n--settings\n{\"includeCoAuthoredBy\":false,\"attribution\":{\"commit\":\"\",\"pr\":\"\"}}\n"
	if !strings.Contains(string(args), want) {
		t.Errorf("claude got %q, want it to contain %q", args, want)
	}
}
