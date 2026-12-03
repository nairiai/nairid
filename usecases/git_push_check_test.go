package usecases

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nairid/clients"
)

// serveOverHTTP serves the bare remote through git http-backend (smart HTTP, push enabled) and
// returns its URL.
func serveOverHTTP(t *testing.T, r *pushRuleRepo) string {
	t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	r.git(r.remote, "config", "http.receivepack", "true")
	srv := httptest.NewServer(&cgi.Handler{
		Path: gitPath,
		Args: []string{"http-backend"},
		Env: []string{
			"GIT_PROJECT_ROOT=" + filepath.Dir(r.remote), "GIT_HTTP_EXPORT_ALL=1",
			"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "HOME=" + t.TempDir(),
		},
		InheritEnv: []string{"PATH"},
	})
	t.Cleanup(srv.Close)
	return srv.URL + "/" + filepath.Base(r.remote)
}

// Only stdout is read as git's answer: with trace output on stderr, a job is still read as on its
// own branch, and a turn without changes as one without changes.
func TestNeverPushDefault_OnlyStdoutIsReadAsGitsAnswer(t *testing.T) {
	for _, mode := range []string{"shared clone", "job folder"} {
		t.Run(mode, func(t *testing.T) {
			r := newPushRuleRepo(t, "main")
			jobBranch, dir := r.jobDir(mode)
			config := filepath.Join(t.TempDir(), "gitconfig")
			if err := os.WriteFile(config, []byte("[trace2]\n\tnormalTarget = 1\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Setenv("GIT_CONFIG_GLOBAL", config)

			res, err := r.endTurn(dir)
			if err != nil || res.Branch != jobBranch || r.remoteRef(jobBranch) != "" {
				t.Fatalf("turn without changes: result %+v, err %v; want %s kept and nothing pushed", res, err, jobBranch)
			}
			r.write(dir, "work.txt", "w\n")
			res, err = r.endTurn(dir)
			head, _ := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
			if err != nil || res.Branch != jobBranch || r.remoteRef(jobBranch) != strings.TrimSpace(string(head)) {
				t.Fatalf("turn with changes: result %+v, err %v; want the work pushed to %s", res, err, jobBranch)
			}
		})
	}
}

// What git prints on stderr while asking the remote is never read as the remote's answer: here a
// config value git echoes in a warning holds a line that looks like one, with the remote naming
// its default and with a remote that does not name it.
func TestNeverPushDefault_WarningTextIsNotTheRemotesAnswer(t *testing.T) {
	for _, mode := range []string{"shared clone", "job folder", "shared clone, default not named", "job folder, default not named"} {
		t.Run(mode, func(t *testing.T) {
			r := newPushRuleRepo(t, "main")
			r.git(r.repo, "remote", "set-url", "origin", serveOverHTTP(t, r))
			r.git(r.repo, "fetch", "-q", "origin")
			jobBranch, dir := r.jobDir(strings.TrimSuffix(mode, ", default not named"))
			if strings.HasSuffix(mode, "default not named") {
				r.git(r.remote, "symbolic-ref", "HEAD", "refs/heads/unborn")
			}
			r.git(dir, "config", "http.version", "x\nref: refs/heads/zzz\tHEAD\ny")
			if strings.HasPrefix(mode, "job folder") {
				r.git(dir, "checkout", "-q", "--ignore-other-worktrees", "main")
			} else {
				r.git(dir, "checkout", "-q", "main")
			}
			r.write(dir, "work.txt", "w\n")

			res, err := r.endTurn(dir)
			r.requireDefaultUntouched(r.base)
			if strings.HasSuffix(mode, "default not named") {
				if !errors.Is(err, clients.ErrNotPushable) || r.remoteRef(r.job) != "" {
					t.Errorf("end of turn = %v, remote %s = %.7s; want nothing pushed", err, r.job, r.remoteRef(r.job))
				}
				r.requireWorkKeptOnNewBranch(dir, jobBranch, "work.txt")
				return
			}
			if err != nil {
				t.Fatalf("end of turn: %v", err)
			}
			r.requireDefaultUntouched(r.base)
			r.requireWorkOnNewBranch(dir, res.Branch, jobBranch, "work.txt")
		})
	}
}

// moveRemoteOutOfTheClonesConfig keeps origin working for fetch and push, but from the user's
// global config instead of the clone's own, where git remote get-url does not look.
func moveRemoteOutOfTheClonesConfig(t *testing.T, r *pushRuleRepo, dir string) {
	t.Helper()
	global := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(global, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	url := r.git(dir, "config", "remote.origin.url")
	fetch := r.git(dir, "config", "remote.origin.fetch")
	r.git(dir, "config", "--remove-section", "remote.origin")
	r.git(dir, "config", "--file", global, "remote.origin.url", url)
	r.git(dir, "config", "--file", global, "remote.origin.fetch", fetch)
	r.git(dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/zzz")
}

func checkoutInJob(r *pushRuleRepo, mode, dir, branch string) {
	if mode == "job folder" {
		r.git(dir, "checkout", "-q", "--ignore-other-worktrees", branch)
	} else {
		r.git(dir, "checkout", "-q", branch)
	}
}

// requireWorkKeptOnNewBranch fails unless the job moved to a new nairid branch, dir is on it, and
// it holds file, pushed or not.
func (r *pushRuleRepo) requireWorkKeptOnNewBranch(dir, oldBranch, file string) {
	r.t.Helper()
	if !strings.HasPrefix(r.job, "nairid/") || r.job == oldBranch {
		r.t.Fatalf("the job is on %q, want a new nairid/ branch (old %q)", r.job, oldBranch)
	}
	if current := r.git(dir, "branch", "--show-current"); current != r.job {
		r.t.Errorf("folder is on %q, want %q", current, r.job)
	}
	if _, err := exec.Command("git", "-C", dir, "cat-file", "-e", r.job+":"+file).CombinedOutput(); err != nil {
		if _, err := os.Stat(filepath.Join(dir, file)); err != nil {
			r.t.Errorf("%s is neither committed on %s nor in the folder", file, r.job)
		}
	}
}

// When the remote cannot be asked, a branch that is not the job's own is never pushed, whatever it
// is called: here the default is develop and the clone's origin/HEAD points elsewhere.
func TestNeverPushDefault_DefaultUnknownWithTheRemoteOutsideTheClonesConfig(t *testing.T) {
	for _, mode := range []string{"shared clone", "job folder"} {
		t.Run(mode, func(t *testing.T) {
			r := newPushRuleRepo(t, "develop")
			jobBranch, dir := r.jobDir(mode)
			moveRemoteOutOfTheClonesConfig(t, r, dir)
			checkoutInJob(r, mode, dir, "develop")
			r.write(dir, "work.txt", "w\n")

			_, err := r.endTurn(dir)
			t.Logf("end of turn: %v", err)
			r.requireDefaultUntouched(r.base)
			r.requireWorkKeptOnNewBranch(dir, jobBranch, "work.txt")
		})
	}
}

// The stop or timeout save of a job whose turn ended on the default branch while the remote could
// not be asked: the work stays on the job's own branch, and develop is never pushed.
func TestNeverPushDefault_StopSaveWhileTheDefaultIsUnknown(t *testing.T) {
	for _, mode := range []string{"shared clone", "job folder"} {
		t.Run(mode, func(t *testing.T) {
			r := newPushRuleRepo(t, "develop")
			jobBranch, dir := r.jobDir(mode)
			worktree := ""
			if mode == "job folder" {
				worktree = dir
			}
			moveRemoteOutOfTheClonesConfig(t, r, dir)
			checkoutInJob(r, mode, dir, "develop")
			r.write(dir, "tool.txt", "t\n")
			r.git(dir, "add", "-A")
			r.git(dir, "commit", "-q", "-m", "commit made on develop")
			if _, err := r.endTurn(dir); err != nil {
				t.Fatalf("turn 1: %v", err)
			}
			r.requireWorkKeptOnNewBranch(dir, jobBranch, "tool.txt")
			stored := r.job

			if worktree != "" {
				if err := r.uc.PrepareWorktreeForJob(worktree, stored); err != nil {
					t.Logf("PrepareWorktreeForJob: %v", err)
				}
			} else if err := r.uc.SwitchToJobBranch(stored); err != nil {
				t.Logf("SwitchToJobBranch: %v", err)
			}
			r.git(dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/zzz")
			r.write(dir, "turn2.txt", "s\n")
			branch, err := r.uc.CommitStoppedWork(worktree, stored)
			t.Logf("stop save: branch %q, err %v", branch, err)

			r.requireDefaultUntouched(r.base)
			if branch != stored {
				t.Errorf("the stop save went to %q, want the job's %q", branch, stored)
			}
			if subject := r.git(dir, "log", "-1", "--format=%s", stored); subject != stoppedWorkCommitMessage {
				t.Errorf("%s head = %q, want the WIP commit", stored, subject)
			}
		})
	}
}

// A remote that refuses the lookup but would take the push: nothing is pushed, not even the job's own branch,
// and the work stays committed on it. The tool's develop is not pushed either, and its work moves to a new branch.
func TestNeverPushDefault_NothingIsPushedWhileTheLookupFails(t *testing.T) {
	for _, mode := range []string{"shared clone", "job folder"} {
		t.Run(mode, func(t *testing.T) {
			r := newPushRuleRepo(t, "develop")
			r.git(r.repo, "remote", "set-url", "origin", serveOverHTTP(t, r))
			r.git(r.repo, "fetch", "-q", "origin")
			jobBranch, dir := r.jobDir(mode)
			r.git(r.remote, "config", "http.uploadpack", "false")
			r.write(dir, "work.txt", "w\n")

			if _, err := r.endTurn(dir); !errors.Is(err, clients.ErrNotPushable) {
				t.Errorf("end of turn = %v, want ErrNotPushable", err)
			}
			if r.job != jobBranch || r.remoteRef(jobBranch) != "" {
				t.Fatalf("job on %q, remote %s = %.7s; want the job's own branch kept and not pushed", r.job, jobBranch, r.remoteRef(jobBranch))
			}
			r.git(dir, "cat-file", "-e", jobBranch+":work.txt")

			checkoutInJob(r, mode, dir, "develop")
			r.write(dir, "on-develop.txt", "d\n")
			_, err := r.endTurn(dir)
			t.Logf("end of turn on develop: %v", err)
			r.requireDefaultUntouched(r.base)
			r.requireWorkKeptOnNewBranch(dir, jobBranch, "on-develop.txt")
			if r.remoteRef(r.job) != "" {
				t.Errorf("%s was pushed while the lookup failed", r.job)
			}
		})
	}
}

// newRemoteElsewhere returns a bare remote whose default branch is "other".
func newRemoteElsewhere(t *testing.T, r *pushRuleRepo) string {
	elsewhere := filepath.Join(t.TempDir(), "elsewhere.git")
	r.git("", "init", "-q", "--bare", "-b", "other", elsewhere)
	r.git(r.seed, "push", "-q", elsewhere, r.defaultBranch+":other")
	return elsewhere
}

// A push to origin that does not go to exactly the URL the check asks (here a second push URL)
// leaves the default unchecked: the job's own branch is still pushed, and no other branch is.
func TestNeverPushDefault_SecondPushURLLeavesTheDefaultUnchecked(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	jobBranch, dir := r.jobDir("shared clone")
	other := newRemoteElsewhere(t, r)
	r.git(dir, "config", "--add", "remote.origin.pushurl", r.remote)
	r.git(dir, "config", "--add", "remote.origin.pushurl", other)
	r.write(dir, "work.txt", "w\n")

	if _, err := r.endTurn(dir); err != nil {
		t.Fatalf("end of turn: %v", err)
	}
	if r.job != jobBranch || r.remoteRef(jobBranch) != r.git(dir, "rev-parse", "HEAD") {
		t.Errorf("job on %q, remote %s = %.7s; want the job's branch pushed", r.job, jobBranch, r.remoteRef(jobBranch))
	}
	err := checkPush(r.uc.GetGitClient(), dir, "feature", jobBranch)
	if !errors.Is(err, clients.ErrNotPushable) || !strings.Contains(err.Error(), "the default branch could not be checked") {
		t.Errorf("a branch that is not the job's = %v, want ErrNotPushable saying the default could not be checked", err)
	}
	r.requireDefaultUntouched(r.base)
}

// upstreamState is what later code reads after a push of branch: its branch config, upstream,
// push target, remote-tracking branch and status line, with the branch name replaced by B.
func upstreamState(r *pushRuleRepo, dir, branch string) map[string]string {
	run := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		text := strings.ReplaceAll(strings.TrimSpace(string(out)), branch, "B")
		if err != nil {
			text += " (failed)"
		}
		return text
	}
	var config []string
	for _, line := range strings.Split(run("config", "--get-regexp", `^branch\.`), "\n") {
		if strings.HasPrefix(line, "branch.B.") {
			config = append(config, line)
		}
	}
	slices.Sort(config) // readers do not depend on the order of keys in the file
	local := run("rev-parse", "refs/heads/"+branch)
	return map[string]string{
		"config":       strings.Join(config, "\n"),
		"upstream":     run("rev-parse", "--abbrev-ref", branch+"@{upstream}"),
		"push":         run("rev-parse", "--abbrev-ref", branch+"@{push}"),
		"tracking":     fmt.Sprint(run("rev-parse", "refs/remotes/origin/"+branch) == local),
		"remote":       fmt.Sprint(r.remoteRef(branch) == local),
		"status":       strings.SplitN(run("status", "-sb"), "\n", 2)[0],
		"tracking log": run("reflog", "show", "--format=%gs", "refs/remotes/origin/"+branch),
		"has upstream": fmt.Sprint(run("rev-parse", "@{u}") == local),
	}
}

// After a normal job's turn, later code reads the same git state as after the
// "git push -u origin <branch>" of release 0.0.142: branch config, upstream, push target,
// remote-tracking branch, status line and the remote's branches, with the user's push and branch
// settings that change them.
func TestNeverPushDefault_StateAfterThePushIsAsBefore(t *testing.T) {
	configs := map[string]string{
		"no settings":                   "",
		"branch.autoSetupMerge=always":  "[branch]\n\tautoSetupMerge = always\n",
		"push.default=current":          "[push]\n\tdefault = current\n",
		"push.default=upstream":         "[push]\n\tdefault = upstream\n",
		"branch.autoSetupRebase=always": "[branch]\n\tautoSetupRebase = always\n",
	}
	for name, config := range configs {
		for _, mode := range []string{"shared clone", "job folder"} {
			t.Run(name+", "+mode, func(t *testing.T) {
				global := filepath.Join(t.TempDir(), "gitconfig")
				if err := os.WriteFile(global, []byte(config), 0o644); err != nil {
					t.Fatal(err)
				}
				state := func(r *pushRuleRepo, dir, branch string) map[string]string {
					s := upstreamState(r, dir, branch)
					s["remote branches"] = strings.ReplaceAll(r.git(r.remote, "for-each-ref", "--format=%(refname)"), branch, "B")
					s["remote default"] = fmt.Sprint(r.remoteRef("main") == r.base)
					return s
				}

				before := newPushRuleRepo(t, "main")
				t.Setenv("GIT_CONFIG_GLOBAL", global)
				beforeBranch, beforeDir := before.jobDir(mode)
				before.write(beforeDir, "work.txt", "w\n")
				before.git(beforeDir, "add", "-A")
				before.git(beforeDir, "commit", "-q", "-m", "w")
				before.git(beforeDir, "push", "-q", "-u", "origin", beforeBranch)
				want := state(before, beforeDir, beforeBranch)

				now := newPushRuleRepo(t, "main")
				t.Setenv("GIT_CONFIG_GLOBAL", global)
				nowBranch, nowDir := now.jobDir(mode)
				now.write(nowDir, "work.txt", "w\n")
				if _, err := now.endTurn(nowDir); err != nil {
					t.Fatalf("end of turn: %v", err)
				}
				got := state(now, nowDir, nowBranch)
				for key := range want {
					if got[key] != want[key] {
						t.Errorf("%s after nairid's turn = %q, after git push -u origin <branch> = %q", key, got[key], want[key])
					}
				}
			})
		}
	}
}

// A branch whose name differs from the default only in letter case counts as the default: on a
// remote whose file system ignores case, pushing Main would update main.
func TestNeverPushDefault_DefaultInAnotherLetterCase(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	r.git(r.remote, "pack-refs", "--all")
	jobBranch, dir := r.jobDir("shared clone")
	r.git(dir, "pack-refs", "--all")
	r.git(dir, "checkout", "-q", "-b", "Main")
	r.write(dir, "work.txt", "w\n")

	res, err := r.endTurn(dir)
	if err != nil {
		t.Fatalf("end of turn: %v", err)
	}
	r.requireDefaultUntouched(r.base)
	if refs := r.git(r.remote, "for-each-ref", "--format=%(refname)", "refs/heads/Main"); refs != "" {
		t.Errorf("the remote got %s", refs)
	}
	r.requireWorkOnNewBranch(dir, res.Branch, jobBranch, "work.txt")
}

// nairid's push sends only the branch: no tag that push.followTags would add, and no push option
// from push.pushOption.
func TestNeverPushDefault_PushSendsNoTagsOrPushOptions(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	jobBranch, dir := r.jobDir("shared clone")
	r.git(r.remote, "config", "receive.advertisePushOptions", "true")
	received := filepath.Join(t.TempDir(), "options")
	hook := "#!/bin/sh\ni=0\nwhile [ $i -lt ${GIT_PUSH_OPTION_COUNT:-0} ]; do eval echo \\$GIT_PUSH_OPTION_$i >> " + received + "; i=$((i+1)); done\n"
	if err := os.WriteFile(filepath.Join(r.remote, "hooks", "post-receive"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	r.git(dir, "config", "push.followTags", "true")
	r.git(dir, "config", "push.pushOption", "merge_request.create")
	r.write(dir, "one.txt", "1\n")
	r.git(dir, "add", "-A")
	r.git(dir, "commit", "-q", "-m", "one")
	r.git(dir, "tag", "-a", "-m", "t", "v9")
	r.write(dir, "two.txt", "2\n")

	if _, err := r.endTurn(dir); err != nil {
		t.Fatalf("end of turn: %v", err)
	}
	if r.remoteRef(jobBranch) != r.git(dir, "rev-parse", "HEAD") {
		t.Fatalf("the job's branch was not pushed")
	}
	if tags := r.git(r.remote, "tag"); tags != "" {
		t.Errorf("tags reached the remote: %q", tags)
	}
	if got, _ := os.ReadFile(received); len(got) != 0 {
		t.Errorf("the remote received push options: %q", got)
	}
}

// The push functions themselves refuse what they may not push, whatever called them, and leave the
// remote as it was.
func TestPushBranch_RefusesWhatItMayNotPush(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	client := r.uc.GetGitClient()
	r.git(r.repo, "checkout", "-q", "main")
	r.write(r.repo, "work.txt", "w\n")
	r.git(r.repo, "add", "-A")
	r.git(r.repo, "commit", "-q", "-m", "w")
	for _, name := range []string{"main", "Main", "MAIN", "+main", "-x", "main:main"} {
		if err := client.PushBranchFromWorktree(r.repo, name, name, nil); !errors.Is(err, clients.ErrNotPushable) {
			t.Errorf("PushBranchFromWorktree(%q) = %v, want ErrNotPushable", name, err)
		}
	}
	r.requireDefaultUntouched(r.base)
	if refs := r.git(r.remote, "for-each-ref", "--format=%(refname)"); refs != "refs/heads/main" {
		t.Errorf("remote refs = %q, want only refs/heads/main", refs)
	}

	// With the default unknown, nothing; once the remote names it again, the job's own branch.
	r.git(r.remote, "symbolic-ref", "HEAD", "refs/heads/unborn")
	r.git(r.repo, "branch", "feature")
	job := "nairid/brave-otter-20261202-101010"
	r.git(r.repo, "branch", job)
	for _, name := range []string{"feature", job} {
		if err := client.PushBranchFromWorktree(r.repo, name, job, nil); !errors.Is(err, clients.ErrNotPushable) {
			t.Errorf("PushBranch(%s) with the default unknown = %v, want ErrNotPushable", name, err)
		}
	}
	if r.remoteRef("feature") != "" || r.remoteRef(job) != "" {
		t.Errorf("remote feature = %q, %s = %q; want nothing pushed", r.remoteRef("feature"), job, r.remoteRef(job))
	}
	r.git(r.remote, "symbolic-ref", "HEAD", "refs/heads/main")
	if err := client.PushBranchFromWorktree(r.repo, job, job, nil); err != nil {
		t.Errorf("PushBranch of the job's own branch once the default is known = %v", err)
	}
	if r.remoteRef(job) != r.git(r.repo, "rev-parse", job) {
		t.Errorf("remote %s = %q; want the job's branch pushed", job, r.remoteRef(job))
	}
}

// The refspec: the branch is pushed under its own name, also when a tag has the same name, a new
// branch is created, the tag is not sent, and nothing is forced.
func TestPushBranch_PushesExactlyTheNamedBranch(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	client := r.uc.GetGitClient()
	job := "nairid/brave-otter-20261202-101010"
	r.git(r.repo, "checkout", "-q", "-b", job)
	r.write(r.repo, "work.txt", "w\n")
	r.git(r.repo, "add", "-A")
	r.git(r.repo, "commit", "-q", "-m", "w")
	r.git(r.repo, "tag", job, r.base)

	if err := client.PushBranchFromWorktree(r.repo, job, job, nil); err != nil {
		t.Fatalf("PushBranch: %v", err)
	}
	if r.remoteRef(job) != r.git(r.repo, "rev-parse", "refs/heads/"+job) {
		t.Errorf("remote %s = %q, want the branch's commit", job, r.remoteRef(job))
	}
	if refs := r.git(r.remote, "for-each-ref", "--format=%(refname)"); refs != "refs/heads/main\nrefs/heads/"+job {
		t.Errorf("remote refs = %q, want main and the job's branch only", refs)
	}
	r.requireDefaultUntouched(r.base)

	r.git(r.repo, "reset", "-q", "--hard", r.base)
	r.write(r.repo, "other.txt", "o\n")
	r.git(r.repo, "add", "-A")
	r.git(r.repo, "commit", "-q", "-m", "diverged")
	pushed := r.remoteRef(job)
	if err := client.PushBranchFromWorktree(r.repo, job, job, nil); err == nil || r.remoteRef(job) != pushed {
		t.Errorf("a push that needs force: err %v, remote %s %.7s -> %.7s", err, job, pushed, r.remoteRef(job))
	}
}

// While the remote does not answer within the timeout, nothing is pushed, not even the job's own branch, and
// each push gives up after the wait. Once the remote answers, the job's own branch is pushed.
func TestPushBranch_NothingIsPushedWhileTheLookupTimesOut(t *testing.T) {
	if clients.RemoteHeadTimeout != 10*time.Second {
		t.Errorf("RemoteHeadTimeout = %s, want 10s", clients.RemoteHeadTimeout)
	}
	defer func(timeout time.Duration) { clients.RemoteHeadTimeout = timeout }(clients.RemoteHeadTimeout)
	clients.RemoteHeadTimeout = time.Second

	r := newPushRuleRepo(t, "main")
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	r.git(r.remote, "config", "http.receivepack", "true")
	backend := &cgi.Handler{
		Path: gitPath,
		Args: []string{"http-backend"},
		Env: []string{
			"GIT_PROJECT_ROOT=" + filepath.Dir(r.remote), "GIT_HTTP_EXPORT_ALL=1",
			"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "HOME=" + t.TempDir(),
		},
		InheritEnv: []string{"PATH"},
	}
	var hang atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if hang.Load() && strings.Contains(req.URL.String(), "git-upload-pack") {
			<-req.Context().Done()
			return
		}
		backend.ServeHTTP(w, req)
	}))
	t.Cleanup(srv.Close)
	r.git(r.repo, "remote", "set-url", "origin", srv.URL+"/"+filepath.Base(r.remote))
	jobBranch, dir := r.jobDir("job folder")
	r.write(dir, "work.txt", "w\n")
	r.git(dir, "add", "-A")
	r.git(dir, "commit", "-q", "-m", "w")
	r.git(dir, "branch", "feature")
	hang.Store(true)

	start := time.Now()
	for _, name := range []string{"feature", jobBranch} {
		if err := r.uc.GetGitClient().PushBranchFromWorktree(dir, name, jobBranch, nil); !errors.Is(err, clients.ErrNotPushable) {
			t.Errorf("PushBranchFromWorktree(%s) = %v, want ErrNotPushable", name, err)
		}
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("two pushes took %s with a 1s lookup timeout", took)
	}
	if r.remoteRef(jobBranch) != "" || r.remoteRef("feature") != "" {
		t.Errorf("remote %s = %q, feature = %q; want nothing pushed", jobBranch, r.remoteRef(jobBranch), r.remoteRef("feature"))
	}

	hang.Store(false)
	if err := r.uc.GetGitClient().PushBranchFromWorktree(dir, jobBranch, jobBranch, nil); err != nil {
		t.Fatalf("PushBranchFromWorktree(job branch) once the remote answers: %v", err)
	}
	if r.remoteRef(jobBranch) != r.git(dir, "rev-parse", "HEAD") || r.remoteRef("feature") != "" {
		t.Errorf("remote %s = %q, feature = %q; want only the job's branch pushed", jobBranch, r.remoteRef(jobBranch), r.remoteRef("feature"))
	}
}

// The default branch cannot be checked first, as a push goes to another URL than the one asked, and origin's
// default is the job's own branch: origin is asked once more right before the push, and nothing is pushed. The
// work stays committed on the job's branch.
func TestNeverPushDefault_TheJobsOwnBranchIsNotPushedWhileItIsTheDefault(t *testing.T) {
	for _, mode := range []string{"shared clone", "job folder"} {
		t.Run(mode, func(t *testing.T) {
			r := newPushRuleRepo(t, "main")
			jobBranch, dir := r.jobDir(mode)
			r.git(r.remote, "branch", jobBranch, "main")
			r.git(r.remote, "symbolic-ref", "HEAD", "refs/heads/"+jobBranch)
			before := r.remoteRef(jobBranch)
			r.git(dir, "config", "remote.origin.pushurl", "file://"+r.remote)
			r.write(dir, "work.txt", "w\n")

			if _, err := r.endTurn(dir); !errors.Is(err, clients.ErrNotPushable) {
				t.Errorf("end of turn = %v, want ErrNotPushable", err)
			}
			if got := r.remoteRef(jobBranch); got != before {
				t.Errorf("the default branch %s moved from %.7s to %.7s", jobBranch, before, got)
			}
			r.git(dir, "cat-file", "-e", r.job+":work.txt")
		})
	}
}

// A push that does not end is stopped after PushTimeout and fails; its work stays on the job's branch.
func TestPushBranch_APushThatHangsIsStoppedAfterPushTimeout(t *testing.T) {
	if clients.PushTimeout != 5*time.Minute {
		t.Errorf("PushTimeout = %s, want 5m", clients.PushTimeout)
	}
	defer func(timeout time.Duration) { clients.PushTimeout = timeout }(clients.PushTimeout)
	clients.PushTimeout = 2 * time.Second

	r := newPushRuleRepo(t, "main")
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	r.git(r.remote, "config", "http.receivepack", "true")
	backend := &cgi.Handler{
		Path: gitPath,
		Args: []string{"http-backend"},
		Env: []string{
			"GIT_PROJECT_ROOT=" + filepath.Dir(r.remote), "GIT_HTTP_EXPORT_ALL=1",
			"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "HOME=" + t.TempDir(),
		},
		InheritEnv: []string{"PATH"},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.Contains(req.URL.String(), "git-receive-pack") {
			<-req.Context().Done()
			return
		}
		backend.ServeHTTP(w, req)
	}))
	t.Cleanup(srv.Close)
	r.git(r.repo, "remote", "set-url", "origin", srv.URL+"/"+filepath.Base(r.remote))
	jobBranch, dir := r.jobDir("job folder")
	r.write(dir, "work.txt", "w\n")
	r.git(dir, "add", "-A")
	r.git(dir, "commit", "-q", "-m", "w")

	start := time.Now()
	err = r.uc.GetGitClient().PushBranchFromWorktree(dir, jobBranch, jobBranch, nil)
	if took := time.Since(start); err == nil || took > 15*time.Second {
		t.Errorf("a push that hangs returned %v after %s, want an error within the 2s limit", err, took)
	}
	if r.remoteRef(jobBranch) != "" {
		t.Error("the push that hung moved the remote")
	}
	r.git(dir, "cat-file", "-e", jobBranch+":work.txt")
}

// A normal job asks the remote once in a turn with changes and never in a turn without, and a stop
// save that moves the work asks once: what it learned before its commit is used for its push.
func TestNeverPushDefault_LookupsPerTurn(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	jobBranch, dir := r.jobDir("job folder")
	shim := t.TempDir()
	calls := filepath.Join(shim, "calls")
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nfor a in \"$@\"; do [ \"$a\" = ls-remote ] && echo x >> " + calls + "; done\nexec " + gitPath + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(shim, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	count := func() int {
		data, _ := os.ReadFile(calls)
		_ = os.Remove(calls)
		return strings.Count(string(data), "x")
	}

	if _, err := r.endTurn(dir); err != nil || count() != 0 {
		t.Errorf("turn without changes: err %v; want no lookup", err)
	}
	r.write(dir, "work.txt", "w\n")
	if _, err := r.endTurn(dir); err != nil {
		t.Fatalf("turn with changes: %v", err)
	}
	if n := count(); n != 1 {
		t.Errorf("turn with changes asked the remote %d times, want 1", n)
	}
	r.write(dir, "stopped.txt", "s\n")
	if _, err := r.stopSave(dir, jobBranch); err != nil {
		t.Fatalf("stop save: %v", err)
	}
	if n := count(); n != 1 {
		t.Errorf("stop save asked the remote %d times, want 1", n)
	}
	r.git(dir, "checkout", "-q", "--ignore-other-worktrees", "main")
	r.write(dir, "on-main.txt", "m\n")
	branch, err := r.stopSave(dir, "main")
	if err != nil {
		t.Fatalf("stop save of a job stored on main: %v", err)
	}
	if n := count(); n != 1 {
		t.Errorf("stop save that moved the work asked the remote %d times, want 1", n)
	}
	r.requireDefaultUntouched(r.base)
	r.requireWorkOnNewBranch(dir, branch, "main", "on-main.txt")
}

// Settings in the clone that name another place to push, or push more than the branch: the default
// branch is never pushed and the work is kept on a new branch of the job.
func TestNeverPushDefault_SettingsThatNameAnotherPushDestination(t *testing.T) {
	settings := map[string]func(r *pushRuleRepo, elsewhere string){
		"pushInsteadOf from another URL": func(r *pushRuleRepo, elsewhere string) {
			r.git(r.repo, "config", "remote.origin.url", elsewhere)
			r.git(r.repo, "config", "url."+r.remote+".pushInsteadOf", elsewhere)
		},
		"insteadOf for fetch, pushInsteadOf for push": func(r *pushRuleRepo, elsewhere string) {
			r.git(r.repo, "config", "remote.origin.url", "alias:x")
			r.git(r.repo, "config", "url."+elsewhere+".insteadOf", "alias:x")
			r.git(r.repo, "config", "url."+r.remote+".pushInsteadOf", "alias:x")
		},
		"pushurl from an included file": func(r *pushRuleRepo, elsewhere string) {
			included := filepath.Join(r.t.TempDir(), "included")
			r.write(filepath.Dir(included), "included", "[remote \"origin\"]\n\tpushurl = "+r.remote+"\n")
			r.git(r.repo, "config", "remote.origin.url", elsewhere)
			r.git(r.repo, "config", "include.path", included)
		},
		"remote.pushDefault and branch.pushRemote": func(r *pushRuleRepo, elsewhere string) {
			r.git(r.repo, "remote", "add", "elsewhere", elsewhere)
			r.git(r.repo, "config", "remote.pushDefault", "elsewhere")
			r.git(r.repo, "config", "branch.main.pushRemote", "elsewhere")
		},
		"push.default matching": func(r *pushRuleRepo, _ string) {
			r.git(r.repo, "config", "push.default", "matching")
		},
	}
	for name, set := range settings {
		t.Run(name, func(t *testing.T) {
			r := newPushRuleRepo(t, "main")
			elsewhere := newRemoteElsewhere(t, r)
			jobBranch, dir := r.jobDir("shared clone")
			set(r, elsewhere)
			r.git(dir, "checkout", "-q", "main")
			r.write(dir, "tool.txt", "t\n")
			r.git(dir, "add", "-A")
			r.git(dir, "commit", "-q", "-m", "commit made on main")
			r.write(dir, "work.txt", "w\n")

			res, err := r.endTurn(dir)
			if err != nil {
				t.Fatalf("end of turn: %v", err)
			}
			r.requireDefaultUntouched(r.base)
			if got := r.git(elsewhere, "for-each-ref", "--format=%(refname)"); got != "refs/heads/other" {
				t.Errorf("the other repository got %q", got)
			}
			r.requireWorkOnNewBranch(dir, res.Branch, jobBranch, "work.txt")
			r.git(r.remote, "cat-file", "-e", "refs/heads/"+res.Branch+":tool.txt")
		})
	}

	t.Run("two URLs on origin", func(t *testing.T) {
		r := newPushRuleRepo(t, "main")
		elsewhere := newRemoteElsewhere(t, r)
		jobBranch, dir := r.jobDir("shared clone")
		r.git(r.repo, "config", "remote.origin.url", elsewhere)
		r.git(r.repo, "config", "--add", "remote.origin.url", r.remote)
		r.git(dir, "checkout", "-q", "main")
		r.write(dir, "work.txt", "w\n")

		res, err := r.endTurn(dir)
		if err != nil {
			t.Fatalf("end of turn: %v", err)
		}
		r.requireDefaultUntouched(r.base)
		r.requireWorkOnNewBranch(dir, res.Branch, jobBranch, "work.txt")
		if refs := r.git(elsewhere, "for-each-ref", "--format=%(refname)", "refs/heads/main"); refs != "" {
			t.Errorf("the other repository got %s", refs)
		}
	})

	// With remote.origin.mirror set, git refuses a push that names a branch, as it did before: the
	// turn fails and the work stays committed on a new branch of the job.
	t.Run("remote.origin.mirror", func(t *testing.T) {
		r := newPushRuleRepo(t, "main")
		jobBranch, dir := r.jobDir("shared clone")
		r.git(r.repo, "config", "remote.origin.mirror", "true")
		r.git(dir, "checkout", "-q", "main")
		r.write(dir, "work.txt", "w\n")

		if _, err := r.endTurn(dir); err == nil {
			t.Fatal("end of turn with remote.origin.mirror: want git's refusal")
		}
		r.requireDefaultUntouched(r.base)
		if !strings.HasPrefix(r.job, "nairid/") || r.job == jobBranch {
			t.Fatalf("the work is on %q, want a new nairid/ branch", r.job)
		}
		r.git(dir, "cat-file", "-e", r.job+":work.txt")
		if refs := r.git(r.remote, "for-each-ref", "--format=%(refname)"); refs != "refs/heads/main" {
			t.Errorf("remote refs = %q, want only main", refs)
		}
	})
}

// A branch is pushed under its own name only: a branch named refs/heads/main or heads/main, or one
// that is a symbolic ref to main, does not update the remote's main.
func TestPushBranch_NamesThatPointAtTheDefault(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	client := r.uc.GetGitClient()
	r.git(r.repo, "checkout", "-q", "-b", "start")
	r.write(r.repo, "work.txt", "w\n")
	r.git(r.repo, "add", "-A")
	r.git(r.repo, "commit", "-q", "-m", "w")
	head := r.git(r.repo, "rev-parse", "HEAD")
	r.git(r.repo, "update-ref", "refs/heads/refs/heads/main", head)
	r.git(r.repo, "update-ref", "refs/heads/heads/main", head)
	r.git(r.repo, "update-ref", "refs/heads/main", head)
	r.git(r.repo, "symbolic-ref", "refs/heads/job-alias", "refs/heads/main")

	for _, name := range []string{"refs/heads/main", "heads/main", "job-alias"} {
		if err := client.PushBranchFromWorktree(r.repo, name, name, nil); err != nil {
			t.Errorf("PushBranch(%q): %v", name, err)
		}
		if got := r.remoteRef(name); got != head {
			t.Errorf("remote refs/heads/%s = %.7s, want %.7s", name, got, head)
		}
	}
	r.requireDefaultUntouched(r.base)

	r2 := newPushRuleRepo(t, "main")
	jobBranch, dir := r2.jobDir("shared clone")
	r2.git(dir, "symbolic-ref", "refs/heads/job-alias", "refs/heads/main")
	r2.git(dir, "symbolic-ref", "HEAD", "refs/heads/job-alias")
	r2.write(dir, "work.txt", "w\n")
	res, err := r2.endTurn(dir)
	if err != nil {
		t.Fatalf("end of turn on a branch that points at main: %v", err)
	}
	r2.requireDefaultUntouched(r2.base)
	r2.requireWorkOnNewBranch(dir, res.Branch, jobBranch, "work.txt")
}

// nairid's push does not push submodule commits, also when the clone asks for it, and the job's
// branch is still pushed.
func TestNeverPushDefault_SubmoduleCommitsAreNotPushed(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	subRemote := filepath.Join(t.TempDir(), "sub.git")
	r.git("", "init", "-q", "--bare", "-b", "main", subRemote)
	subSeed := t.TempDir()
	r.git(subSeed, "init", "-q", "-b", "main")
	r.write(subSeed, "s", "s\n")
	r.git(subSeed, "add", "s")
	r.git(subSeed, "commit", "-q", "-m", "s")
	r.git(subSeed, "push", "-q", subRemote, "main")
	subBase := r.git(subRemote, "rev-parse", "main")
	jobBranch, dir := r.jobDir("shared clone")
	r.git(dir, "-c", "protocol.file.allow=always", "submodule", "add", "-q", subRemote, "sub")
	sub := filepath.Join(dir, "sub")
	r.git(sub, "checkout", "-q", "main")
	r.write(sub, "in-sub.txt", "x\n")
	r.git(sub, "add", "-A")
	r.git(sub, "commit", "-q", "-m", "commit in the submodule")
	subCommit := r.git(sub, "rev-parse", "HEAD")
	r.git(dir, "config", "push.recurseSubmodules", "on-demand")
	r.git(dir, "config", "submodule.recurse", "true")
	r.write(dir, "work.txt", "w\n")

	if _, err := r.endTurn(dir); err != nil {
		t.Fatalf("end of turn: %v", err)
	}
	if got := r.git(subRemote, "rev-parse", "main"); got != subBase {
		t.Errorf("submodule remote main moved from %.7s to %.7s", subBase, got)
	}
	if r.remoteRef(jobBranch) != r.git(dir, "rev-parse", "HEAD") {
		t.Errorf("the job's branch %s was not pushed", jobBranch)
	}
	r.git(sub, "cat-file", "-e", subCommit)
	r.requireDefaultUntouched(r.base)
}

// toolBranch does what a coding tool may do in a turn: make its own branch, commit on it, push it
// itself, and leave more work uncommitted. It returns the tool's commit.
func toolBranch(r *pushRuleRepo, dir, branch string) string {
	r.git(dir, "checkout", "-q", "-b", branch)
	r.write(dir, "tool.txt", "t\n")
	r.git(dir, "add", "-A")
	r.git(dir, "commit", "-q", "-m", "commit by the tool")
	r.git(dir, "push", "-q", "-u", "origin", branch)
	r.write(dir, "work.txt", "w\n")
	return r.git(dir, "rev-parse", "HEAD")
}

// While the remote names its default, a branch the tool made itself is pushed as it is, under its
// own name: nothing moves, and no other branch reaches the remote.
func TestNeverPushDefault_ToolsOwnBranchIsPushedAsItIs(t *testing.T) {
	for _, mode := range []string{"shared clone", "job folder"} {
		t.Run(mode, func(t *testing.T) {
			r := newPushRuleRepo(t, "main")
			jobBranch, dir := r.jobDir(mode)
			toolBranch(r, dir, "feature-x")

			res, err := r.endTurn(dir)
			if err != nil {
				t.Fatalf("end of turn: %v", err)
			}
			if res.Branch != "feature-x" || r.git(dir, "branch", "--show-current") != "feature-x" {
				t.Errorf("result %q, folder on %q; want feature-x kept", res.Branch, r.git(dir, "branch", "--show-current"))
			}
			if r.remoteRef("feature-x") != r.git(dir, "rev-parse", "HEAD") {
				t.Errorf("remote feature-x = %.7s, want the turn's commit", r.remoteRef("feature-x"))
			}
			if refs := r.git(r.remote, "for-each-ref", "--format=%(refname)"); refs != "refs/heads/feature-x\nrefs/heads/main" {
				t.Errorf("remote refs = %q, want feature-x and main only", refs)
			}
			if local := r.git(dir, "for-each-ref", "--format=%(refname:short)", "refs/heads/nairid/"); local != jobBranch {
				t.Errorf("nairid branches in the clone = %q, want only the job's %s", local, jobBranch)
			}
			if upstream := r.git(dir, "rev-parse", "--abbrev-ref", "feature-x@{upstream}"); upstream != "origin/feature-x" {
				t.Errorf("upstream = %q, want origin/feature-x", upstream)
			}
			r.requireDefaultUntouched(r.base)
		})
	}
}

// While the default branch cannot be checked, the work on a branch the tool made moves to a new
// branch of the job, which is not pushed, and the tool's branch stays as the tool left it, in the
// clone and on the remote.
func TestNeverPushDefault_ToolsOwnBranchWhileTheDefaultIsUnknown(t *testing.T) {
	for _, mode := range []string{"shared clone", "job folder"} {
		t.Run(mode, func(t *testing.T) {
			r := newPushRuleRepo(t, "main")
			jobBranch, dir := r.jobDir(mode)
			toolCommit := toolBranch(r, dir, "feature-x")
			r.git(r.remote, "symbolic-ref", "HEAD", "refs/heads/unborn")

			if _, err := r.endTurn(dir); !errors.Is(err, clients.ErrNotPushable) {
				t.Errorf("end of turn = %v, want ErrNotPushable", err)
			}
			r.requireDefaultUntouched(r.base)
			r.requireWorkKeptOnNewBranch(dir, jobBranch, "work.txt")
			r.git(dir, "cat-file", "-e", r.job+":tool.txt")
			if r.remoteRef(r.job) != "" {
				t.Errorf("%s was pushed while the default was unknown", r.job)
			}
			if got := r.git(dir, "rev-parse", "refs/heads/feature-x"); got != toolCommit {
				t.Errorf("feature-x in the clone moved from %.7s to %.7s", toolCommit, got)
			}
			if got := r.remoteRef("feature-x"); got != toolCommit {
				t.Errorf("remote feature-x moved from %.7s to %.7s", toolCommit, got)
			}
		})
	}
}

// While the remote names no default branch, also when asked once more right before the push, nothing is
// pushed. Work on any branch, whether it is named like a default, is the tool's own, or is the branch
// another job stored, moves to a new branch of the job, which stays in the folder. The branch the work
// was on stays as it was, in the folder and on the remote.
func TestNeverPushDefault_WhileTheDefaultIsUnknownNothingIsPushed(t *testing.T) {
	const otherJobsBranch = "nairid/other-job-20261202-101010"
	for _, mode := range []string{"shared clone", "job folder"} {
		for _, name := range []string{"main", "master", "develop", "trunk", "feature-x", otherJobsBranch} {
			t.Run(mode+", "+name, func(t *testing.T) {
				r := newPushRuleRepo(t, "main")
				jobBranch, dir := r.jobDir(mode)
				if name == otherJobsBranch {
					r.git(dir, "push", "-q", "origin", "HEAD:refs/heads/"+otherJobsBranch)
				}
				r.git(r.remote, "symbolic-ref", "HEAD", "refs/heads/unborn")
				if name == "main" {
					checkoutInJob(r, mode, dir, "main")
				} else {
					r.git(dir, "checkout", "-q", "-b", name)
				}
				localBefore, remoteBefore := r.git(dir, "rev-parse", "HEAD"), r.remoteRef(name)
				r.write(dir, "work.txt", "w\n")

				res, err := r.endTurn(dir)

				r.requireDefaultUntouched(r.base)
				if got := r.remoteRef(name); got != remoteBefore {
					t.Errorf("remote %s moved from %.7s to %.7s", name, remoteBefore, got)
				}
				if got := r.git(dir, "rev-parse", "refs/heads/"+name); got != localBefore {
					t.Errorf("%s in the folder moved from %.7s to %.7s", name, localBefore, got)
				}
				if !errors.Is(err, clients.ErrNotPushable) {
					t.Errorf("end of turn = %v, want ErrNotPushable", err)
				}
				r.requireWorkKeptOnNewBranch(dir, jobBranch, "work.txt")
				if res.Branch == otherJobsBranch || r.job != res.Branch {
					t.Errorf("the job stores %q, want the new branch %q", r.job, res.Branch)
				}
				if r.remoteRef(r.job) != "" {
					t.Errorf("%s was pushed while the remote named no default branch", r.job)
				}
			})
		}
	}
}
