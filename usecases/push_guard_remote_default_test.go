//go:build !windows

package usecases

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// askedRemote makes every ask of origin for its branches run uploadPack, a shell script, first. The push itself
// does not ask: it talks to the remote's receive-pack.
func (r *guardedRepo) askedRemote(t *testing.T, uploadPack string) {
	t.Helper()
	script := filepath.Join(t.TempDir(), "upload-pack")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"+uploadPack+"\nexec git-upload-pack \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.git(r.repo, "config", "remote.origin.uploadpack", script)
}

// The reviewer's case: the default branch changes on GitHub from main to develop and back, both kept. The clone
// still knows main as the default.
func TestPushGuard_RefusesTheDefaultBranchTheRemoteHasAtPushTime(t *testing.T) {
	r := newGuardedRepo(t, "main")
	r.useCase.InstallPushGuard()
	r.git(r.repo, "push", "-q", "origin", "main:develop")
	r.startJobBranch(t, r.repo)

	r.git(r.remote, "symbolic-ref", "HEAD", "refs/heads/develop")
	developBefore := r.remoteBranch("develop")
	out, err := agentPush(r.repo, "origin", "HEAD:develop")
	wantRefused(t, "nairid refused this push: develop is the default branch of this repository.", out, err)
	if r.remoteBranch("develop") != developBefore {
		t.Error("develop moved on the remote while it was the default branch")
	}
	out, err = agentPush(r.repo, "origin", "HEAD:main")
	wantRefused(t, refusedMain, out, err)

	r.git(r.remote, "symbolic-ref", "HEAD", "refs/heads/main")
	if out, err := agentPush(r.repo, "origin", "HEAD:develop"); err != nil {
		t.Errorf("develop is no longer the default branch, its push was refused: %v\n%s", err, out)
	}
	out, err = agentPush(r.repo, "origin", "HEAD:main")
	wantRefused(t, refusedMain, out, err)
}

// A remote whose HEAD names no branch tells nothing: the default branch the clone knows is still refused. When
// the clone does not know one either, the hook lets the push through, as it did before.
func TestPushGuard_ARemoteWithNoHeadFallsBackToTheKnownDefaultBranch(t *testing.T) {
	r := newGuardedRepo(t, "main")
	r.useCase.InstallPushGuard()
	r.startJobBranch(t, r.repo)
	r.git(r.remote, "symbolic-ref", "HEAD", "refs/heads/gone")

	out, err := agentPush(r.repo, "origin", "HEAD:main")
	wantRefused(t, refusedMain, out, err)
	if out, err := agentPush(r.repo, "origin", "HEAD:refs/heads/nairid/job"); err != nil {
		t.Errorf("the push of the job's branch: %v\n%s", err, out)
	}

	r.git(r.repo, "remote", "set-head", "origin", "--delete")
	if out, err := agentPush(r.repo, "origin", "HEAD:main"); err != nil {
		t.Errorf("with no default branch known anywhere the hook refused: %v\n%s", err, out)
	}
}

// An ask that hangs is stopped after 10 seconds, and the default branch the clone knows is refused.
func TestPushGuard_AnAskThatHangsIsBounded(t *testing.T) {
	r := newGuardedRepo(t, "main")
	r.useCase.InstallPushGuard()
	r.startJobBranch(t, r.repo)
	r.askedRemote(t, "sleep 120")

	began := time.Now()
	out, err := agentPush(r.repo, "origin", "HEAD:main")
	took := time.Since(began)
	wantRefused(t, refusedMain, out, err)
	if took < 9*time.Second || took > 60*time.Second {
		t.Errorf("the push took %s, want about 10 seconds", took)
	}
	t.Logf("a push whose ask hangs took %s", took.Round(time.Second))
}

// The cost: a push of another branch by the coding tool asks the remote once more and goes through as before.
// nairid's own push does not run the check: it asks the remote as often as it does with no hook at all.
func TestPushGuard_APushOfAnotherBranchAsksTheRemoteOnce(t *testing.T) {
	r := newGuardedRepo(t, "main")
	r.useCase.InstallPushGuard()
	asks := filepath.Join(t.TempDir(), "asks")
	r.askedRemote(t, "echo ask >> '"+asks+"'")
	r.startJobBranch(t, r.repo)
	countAsks := func() int {
		data, err := os.ReadFile(asks)
		if os.IsNotExist(err) {
			return 0
		}
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(string(data), "ask\n")
	}

	out, err := agentPush(r.repo, "-u", "origin", "HEAD")
	if err != nil {
		t.Fatalf("the push of the job's branch: %v\n%s", err, out)
	}
	if r.remoteBranch("nairid/job") != r.git(r.repo, "rev-parse", "HEAD") {
		t.Error("the job's branch did not reach the remote")
	}
	if got := countAsks(); got != 1 {
		t.Errorf("the coding tool's push asked the remote %d times, want 1", got)
	}

	nairidsOwnPushAsks := func() int {
		t.Helper()
		before := countAsks()
		r.git(r.repo, "commit", "-q", "--allow-empty", "-m", "more agent work")
		if err := r.client.PushBranchFromWorktree(r.repo, "nairid/job", "nairid/job", nil); err != nil {
			t.Fatal(err)
		}
		return countAsks() - before
	}
	withHook := nairidsOwnPushAsks()
	if err := os.Remove(r.hookPath()); err != nil {
		t.Fatal(err)
	}
	if withoutHook := nairidsOwnPushAsks(); withHook != withoutHook {
		t.Errorf("nairid's own push asked the remote %d times with the hook and %d times without", withHook, withoutHook)
	}
}
