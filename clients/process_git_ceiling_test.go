//go:build !windows

package clients

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"nairid/internal/testsupport"
)

// homeThatIsARepo makes a home folder that is a git repository, and an empty job folder in it.
func homeThatIsARepo(t *testing.T) (jobsRoot, jobFolder string) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"commit", "-q", "--allow-empty", "-m", "dotfiles"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = home
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	jobsRoot = filepath.Join(home, ".eksec_jobs", "backend-bot")
	jobFolder = filepath.Join(jobsRoot, "job_1")
	if err := os.MkdirAll(jobFolder, 0o755); err != nil {
		t.Fatal(err)
	}
	return jobsRoot, jobFolder
}

// Every coding tool runs through BuildAgentCommandWithContext. Started in a job folder with the ceiling, git in
// it finds no repository; without it, git takes the home folder's.
func TestAToolStartedWithAGitCeilingFindsNoRepositoryAboveIt(t *testing.T) {
	for _, style := range []string{"self-hosted", "hosted"} {
		for _, tool := range []string{"claude", "codex", "cursor-agent", "opencode"} {
			t.Run(style+"/"+tool, func(t *testing.T) {
				t.Setenv("AGENT_EXEC_USER", "")
				if style == "hosted" {
					testsupport.InstallFakeAgentUser(t)
					t.Setenv("AGENT_EXEC_USER", "agentrunner")
				}
				testsupport.PutFirstOnPath(t, tool,
					"#!/bin/sh\necho \"ceiling=${GIT_CEILING_DIRECTORIES-unset}\"\ngit rev-parse --show-toplevel 2>&1\nexit 0\n")
				jobsRoot, jobFolder := homeThatIsARepo(t)

				withCeiling, err := BuildAgentCommandWithContextAndWorkDir(
					WithGitCeiling(context.Background(), jobsRoot), jobFolder, tool).CombinedOutput()
				if err != nil {
					t.Fatal(err)
				}
				without, err := BuildAgentCommandWithContextAndWorkDir(context.Background(), jobFolder, tool).CombinedOutput()
				if err != nil {
					t.Fatal(err)
				}

				if !strings.Contains(string(withCeiling), "ceiling="+jobsRoot+"\n") ||
					!strings.Contains(string(withCeiling), "not a git repository") {
					t.Errorf("with the ceiling the tool saw:\n%s", withCeiling)
				}
				if !strings.Contains(string(without), "ceiling=unset\n") || strings.Contains(string(without), "not a git repository") {
					t.Errorf("without the ceiling the tool saw:\n%s", without)
				}
			})
		}
	}
}

func TestWithGitCeiling_ReplacesACeilingNairidWasStartedWith(t *testing.T) {
	t.Setenv("AGENT_EXEC_USER", "")
	t.Setenv(GitCeilingVariable, "/somewhere/else")

	cmd := BuildAgentCommandWithContext(WithGitCeiling(context.Background(), "/home/me/.eksec_jobs/ns"), "claude")

	var ceilings []string
	for _, entry := range cmd.Env {
		if strings.HasPrefix(entry, GitCeilingVariable+"=") {
			ceilings = append(ceilings, entry)
		}
	}
	if len(ceilings) != 1 || ceilings[0] != GitCeilingVariable+"=/home/me/.eksec_jobs/ns" {
		t.Errorf("the tool gets %q", ceilings)
	}
}
