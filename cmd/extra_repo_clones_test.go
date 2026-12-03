//go:build !windows

package main

import (
	"strings"
	"testing"
	"time"

	"nairid/clients"
	"nairid/internal/testsupport"
	"nairid/usecases"
)

// startExtraRepoClonesFor runs startExtraRepoClones for an agent with apiKey, its home clone where the hosted
// image puts it, and repos. It gives the hooks set for new jobs.
func startExtraRepoClonesFor(t *testing.T, apiKey string, repos ...string) []func() {
	t.Helper()
	var agentRepos []usecases.RepoName
	for _, repo := range repos {
		name, err := usecases.ParseRepoName(repo)
		if err != nil {
			t.Fatal(err)
		}
		agentRepos = append(agentRepos, name)
	}
	var hooks []func()
	client := clients.NewAgentsApiClient(apiKey, "http://127.0.0.1:1", "agent")
	startExtraRepoClones(client, func(hook func()) { hooks = append(hooks, hook) }, startRepoPath, agentRepos)
	return hooks
}

func TestStartExtraRepoClones_AnAgentWithOneRepoGetsNothing(t *testing.T) {
	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	fake := testsupport.InstallFakeAgentUser(t)
	logs := testsupport.CaptureLog(t)

	for _, repos := range [][]string{nil, {apiRepo}} {
		if hooks := startExtraRepoClonesFor(t, hostedAPIKey, repos...); len(hooks) != 0 {
			t.Errorf("an agent with the repos %v got a hook for new jobs", repos)
		}
	}
	time.Sleep(200 * time.Millisecond)

	if calls := fake.GitArgs(); len(calls) != 0 || fake.SudoCalls() != "" {
		t.Errorf("an agent with one repo ran git %v", calls)
	}
	if logs.String() != "" {
		t.Errorf("an agent with one repo logged:\n%s", logs.String())
	}
}

// Two repos start a pass in the background and set it as the hook for each new job. The hosted home folder is
// not on this machine, so the pass stops at it.
func TestStartExtraRepoClones_AnAgentWithTwoReposStartsAPassAndSetsItForNewJobs(t *testing.T) {
	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	fake := testsupport.InstallFakeAgentUser(t)
	logs := testsupport.CaptureLog(t)

	hooks := startExtraRepoClonesFor(t, hostedAPIKey, apiRepo, webRepo)

	if len(hooks) != 1 {
		t.Fatalf("set %d hooks for new jobs, want one", len(hooks))
	}
	want := "Not cloning this agent's other repos: /home/agentrunner/repos/acme is not a plain folder"
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(logs.String(), want); {
		if time.Now().After(deadline) {
			t.Fatalf("no pass ran at start; the log holds:\n%s", logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if calls := fake.GitArgs(); len(calls) != 0 {
		t.Errorf("git ran %v with no hosted home folder", calls)
	}
}

// nairid on a customer's own machine never clones, whatever repos it is given.
func TestStartExtraRepoClones_ACustomersOwnMachineNeverClones(t *testing.T) {
	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	fake := testsupport.InstallFakeAgentUser(t)
	logs := testsupport.CaptureLog(t)

	for _, apiKey := range []string{"nairid_test", "eksecd_test", "ccagent_test", "SYS_test", ""} {
		if hooks := startExtraRepoClonesFor(t, apiKey, apiRepo, webRepo, "github.com/acme/cli"); len(hooks) != 0 {
			t.Errorf("an agent with the key %q got a hook for new jobs", apiKey)
		}
	}
	time.Sleep(200 * time.Millisecond)

	if calls := fake.GitArgs(); len(calls) != 0 || fake.SudoCalls() != "" {
		t.Errorf("a customer's own machine ran git %v", calls)
	}
	if logs.String() != "" {
		t.Errorf("a customer's own machine logged:\n%s", logs.String())
	}
}
