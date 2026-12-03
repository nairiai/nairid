package usecases

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"nairid/clients"
	"nairid/models"
	"nairid/services"
)

type fixedTextAgent struct{ services.CLIAgent }

func (fixedTextAgent) ContinueConversation(_, _ string) (*services.CLIAgentResult, error) {
	return &services.CLIAgentResult{Output: "Change"}, nil
}

func (fixedTextAgent) ContinueConversationInDir(_, _, _ string) (*services.CLIAgentResult, error) {
	return &services.CLIAgentResult{Output: "Change"}, nil
}

// pushRuleRepo is a clone of a local bare remote whose default branch is defaultBranch, set up the
// way nairid works on one, with a stand-in for gh.
type pushRuleRepo struct {
	t             *testing.T
	git           func(dir string, args ...string) string
	defaultBranch string
	remote        string
	seed          string
	repo          string
	uc            *GitUseCase
	base          string
	job           string // the branch stored on the job, as the handler keeps it
}

func newPushRuleRepo(t *testing.T, defaultBranch string) *pushRuleRepo {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AGENT_EXEC_USER", "")
	git := isolatedGit(t)
	fakeGH(t)
	r := &pushRuleRepo{
		t: t, git: git, defaultBranch: defaultBranch,
		remote: filepath.Join(t.TempDir(), "remote.git"), seed: t.TempDir(), repo: filepath.Join(t.TempDir(), "repo"),
	}
	git("", "init", "-q", "--bare", "-b", defaultBranch, r.remote)
	git(r.seed, "init", "-q", "-b", defaultBranch)
	r.write(r.seed, "README", "base\n")
	git(r.seed, "add", "README")
	git(r.seed, "commit", "-q", "-m", "base")
	git(r.seed, "push", "-q", r.remote, defaultBranch)
	git("", "clone", "-q", r.remote, r.repo)

	client := clients.NewGitClient()
	client.SetRepoPathProvider(func() string { return r.repo })
	appState := models.NewAppState("agent", filepath.Join(t.TempDir(), "state.json"))
	appState.SetRepositoryContext(&models.RepositoryContext{IsRepoMode: true, RepoPath: r.repo})
	r.uc = NewGitUseCase(client, fixedTextAgent{}, appState)
	r.base = r.remoteRef(defaultBranch)
	return r
}

func (r *pushRuleRepo) write(dir, name, content string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *pushRuleRepo) remoteRef(branch string) string {
	out, _ := exec.Command("git", "-C", r.remote, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch).Output()
	return strings.TrimSpace(string(out))
}

// jobDir starts a job the way nairid does: on its own branch in the clone, or in a job folder.
func (r *pushRuleRepo) jobDir(mode string) (string, string) {
	r.t.Helper()
	if mode == "job folder" {
		branch, dir, err := r.uc.PrepareForNewConversationWithWorktree("job1", "")
		if err != nil {
			r.t.Fatalf("PrepareForNewConversationWithWorktree: %v", err)
		}
		r.job = branch
		return branch, dir
	}
	branch, err := r.uc.PrepareForNewConversation("")
	if err != nil {
		r.t.Fatalf("PrepareForNewConversation: %v", err)
	}
	r.job = branch
	return branch, r.repo
}

// endTurn does what the handler does when a turn that may change code ends.
func (r *pushRuleRepo) endTurn(dir string) (*AutoCommitResult, error) {
	r.t.Helper()
	worktree := ""
	if dir != r.repo {
		worktree = dir
	}
	moved, err := r.uc.MoveWorkToPushableBranch(worktree, r.job)
	if err != nil {
		return nil, err
	}
	if moved != "" {
		r.job = moved
	}
	var res *AutoCommitResult
	if worktree != "" {
		res, err = r.uc.AutoCommitChangesInWorktreeIfNeeded("", "s", worktree, r.job, func() bool { return false })
	} else {
		res, err = r.uc.AutoCommitChangesIfNeeded("", "s", r.repo, r.job, func() bool { return false })
	}
	if res != nil && res.BranchName != "" {
		r.job = res.BranchName
	}
	return res, err
}

func (r *pushRuleRepo) stopSave(worktree, storedBranch string) (string, error) {
	return r.uc.CommitStoppedWork(worktree, storedBranch)
}

// requireDefaultUntouched fails unless the remote's default branch is still where it was.
func (r *pushRuleRepo) requireDefaultUntouched(want string) {
	r.t.Helper()
	if got := r.remoteRef(r.defaultBranch); got != want {
		r.t.Fatalf("remote %s moved from %.7s to %.7s", r.defaultBranch, want, got)
	}
}

// requireWorkOnNewBranch fails unless branch is a new nairid branch whose remote head is dir's
// HEAD and holds file.
func (r *pushRuleRepo) requireWorkOnNewBranch(dir, branch, oldBranch, file string) {
	r.t.Helper()
	if !strings.HasPrefix(branch, "nairid/") || branch == oldBranch {
		r.t.Fatalf("work went to %q, want a new nairid/ branch (old %q)", branch, oldBranch)
	}
	if current := r.git(dir, "branch", "--show-current"); current != branch {
		r.t.Errorf("folder is on %q, want %q", current, branch)
	}
	if head := r.git(dir, "rev-parse", "HEAD"); r.remoteRef(branch) != head {
		r.t.Errorf("remote %s = %.7s, want the work %.7s", branch, r.remoteRef(branch), head)
	}
	r.git(r.remote, "cat-file", "-e", "refs/heads/"+branch+":"+file)
}

func TestNeverPushDefault_ToolLeftCloneOnDefault(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	jobBranch, dir := r.jobDir("shared clone")
	r.git(dir, "checkout", "-q", "main")
	r.write(dir, "tool-commit.txt", "x\n")
	r.git(dir, "add", "tool-commit.txt")
	r.git(dir, "commit", "-q", "-m", "commit made on main")
	localMain := r.git(dir, "rev-parse", "main")
	r.write(dir, "left-over.txt", "y\n")

	res, err := r.endTurn(dir)
	if err != nil {
		t.Fatalf("end of turn: %v", err)
	}
	r.requireDefaultUntouched(r.base)
	r.requireWorkOnNewBranch(dir, res.BranchName, jobBranch, "left-over.txt")
	r.git(r.remote, "cat-file", "-e", "refs/heads/"+res.BranchName+":tool-commit.txt")
	if got := r.git(dir, "rev-parse", "main"); got != localMain {
		t.Errorf("local main moved from %.7s to %.7s", localMain, got)
	}
}

func TestNeverPushDefault_ToolCheckedOutDefaultInJobFolder(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	jobBranch, dir := r.jobDir("job folder")
	r.git(dir, "checkout", "-q", "--ignore-other-worktrees", "main")
	r.write(dir, "work.txt", "w\n")

	res, err := r.endTurn(dir)
	if err != nil {
		t.Fatalf("end of turn: %v", err)
	}
	r.requireDefaultUntouched(r.base)
	r.requireWorkOnNewBranch(dir, res.BranchName, jobBranch, "work.txt")
}

func TestNeverPushDefault_StoredBranchNeverBecomesDefault(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	jobBranch, dir := r.jobDir("shared clone")
	r.git(dir, "checkout", "-q", "main")
	res, err := r.endTurn(dir)
	if err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	if res.BranchName == "main" || !strings.HasPrefix(res.BranchName, "nairid/") {
		t.Fatalf("turn 1 stores %q on the job, want a new nairid/ branch", res.BranchName)
	}

	if err := r.uc.SwitchToJobBranch(res.BranchName); err != nil {
		t.Fatalf("SwitchToJobBranch: %v", err)
	}
	r.write(dir, "turn2.txt", "z\n")
	res2, err := r.endTurn(dir)
	if err != nil {
		t.Fatalf("turn 2: %v", err)
	}
	r.requireDefaultUntouched(r.base)
	if res2.BranchName != res.BranchName || r.remoteRef(res.BranchName) == "" {
		t.Errorf("turn 2 pushed %q, want the stored %q", res2.BranchName, res.BranchName)
	}

	// A job an older version stored as "main".
	if err := r.uc.SwitchToJobBranch("main"); err != nil {
		t.Fatalf("SwitchToJobBranch(main): %v", err)
	}
	r.job = "main"
	r.write(dir, "turn3.txt", "t\n")
	res3, err := r.endTurn(dir)
	if err != nil {
		t.Fatalf("turn on a job stored as main: %v", err)
	}
	r.requireDefaultUntouched(r.base)
	r.requireWorkOnNewBranch(dir, res3.BranchName, jobBranch, "turn3.txt")
}

func TestNeverPushDefault_StopSaveOnDefaultMovesTheWork(t *testing.T) {
	for _, stored := range []string{"its own branch", "main"} {
		t.Run("job stored on "+stored, func(t *testing.T) {
			r := newPushRuleRepo(t, "main")
			jobBranch, dir := r.jobDir("shared clone")
			if stored == "main" {
				jobBranch = "main"
			}
			r.git(dir, "checkout", "-q", "main")
			localMain := r.git(dir, "rev-parse", "main")
			r.write(dir, "stopped.txt", "s\n")

			branch, err := r.stopSave("", jobBranch)
			if err != nil {
				t.Fatalf("stop save: %v", err)
			}
			r.requireDefaultUntouched(r.base)
			r.requireWorkOnNewBranch(dir, branch, jobBranch, "stopped.txt")
			if subject := r.git(r.remote, "log", "-1", "--format=%s", branch); subject != stoppedWorkCommitMessage {
				t.Errorf("remote %s head = %q, want the WIP commit", branch, subject)
			}
			if got := r.git(dir, "rev-parse", "main"); got != localMain {
				t.Errorf("local main moved from %.7s to %.7s", localMain, got)
			}
		})
	}
}

func TestNeverPushDefault_PushSettingsInTheClone(t *testing.T) {
	settings := map[string]func(r *pushRuleRepo, dir, jobBranch string){
		"remote.origin.push": func(r *pushRuleRepo, dir, jobBranch string) {
			r.git(dir, "config", "remote.origin.push", "+refs/heads/"+jobBranch+":refs/heads/main")
		},
		"push.default upstream": func(r *pushRuleRepo, dir, _ string) {
			r.git(dir, "config", "push.default", "upstream")
			r.git(dir, "branch", "-q", "--set-upstream-to=origin/main")
		},
	}
	for name, set := range settings {
		for _, mode := range []string{"shared clone", "job folder"} {
			t.Run(name+", "+mode, func(t *testing.T) {
				r := newPushRuleRepo(t, "main")
				jobBranch, dir := r.jobDir(mode)
				set(r, dir, jobBranch)
				r.write(dir, "work.txt", "w\n")

				res, err := r.endTurn(dir)
				if err != nil {
					t.Fatalf("end of turn: %v", err)
				}
				r.requireDefaultUntouched(r.base)
				if res.BranchName != jobBranch || r.remoteRef(jobBranch) != r.git(dir, "rev-parse", "HEAD") {
					t.Errorf("remote %s = %.7s (result %q), want the work", jobBranch, r.remoteRef(jobBranch), res.BranchName)
				}
				if upstream := r.git(dir, "rev-parse", "--abbrev-ref", "@{upstream}"); upstream != "origin/"+jobBranch {
					t.Errorf("upstream = %q, want origin/%s", upstream, jobBranch)
				}
			})
		}
	}
}

func TestNeverPushDefault_PlusNameIsNeverAForcePush(t *testing.T) {
	for _, mode := range []string{"shared clone", "job folder"} {
		t.Run(mode, func(t *testing.T) {
			r := newPushRuleRepo(t, "main")
			jobBranch, dir := r.jobDir(mode)
			r.write(r.seed, "merged.txt", "merged elsewhere\n")
			r.git(r.seed, "add", "merged.txt")
			r.git(r.seed, "commit", "-q", "-m", "merged elsewhere")
			r.git(r.seed, "push", "-q", r.remote, "main")
			merged := r.remoteRef("main")
			r.git(dir, "checkout", "-q", "-b", "+main")
			r.write(dir, "plus.txt", "p\n")

			res, err := r.endTurn(dir)
			if err != nil {
				t.Fatalf("end of turn: %v", err)
			}
			r.requireDefaultUntouched(merged)
			if r.remoteRef("+main") != "" {
				t.Error("a branch named +main reached the remote")
			}
			r.requireWorkOnNewBranch(dir, res.BranchName, jobBranch, "plus.txt")
		})
	}
}

func TestNeverPushDefault_CustomerPushDefaultUpstream(t *testing.T) {
	for _, mode := range []string{"shared clone", "job folder"} {
		t.Run(mode, func(t *testing.T) {
			r := newPushRuleRepo(t, "main")
			config := filepath.Join(t.TempDir(), "gitconfig")
			if err := os.WriteFile(config, []byte("[push]\n\tdefault = upstream\n[branch]\n\tautoSetupMerge = always\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Setenv("GIT_CONFIG_GLOBAL", config)
			jobBranch, dir := r.jobDir(mode)
			r.write(dir, "work.txt", "w\n")

			if _, err := r.endTurn(dir); err != nil {
				t.Fatalf("end of turn: %v", err)
			}
			r.requireDefaultUntouched(r.base)
			if r.remoteRef(jobBranch) != r.git(dir, "rev-parse", "HEAD") {
				t.Errorf("remote %s = %.7s, want the work", jobBranch, r.remoteRef(jobBranch))
			}
		})
	}
}

func TestNeverPushDefault_NormalJobUnchangedAndNeverForced(t *testing.T) {
	for _, mode := range []string{"shared clone", "job folder"} {
		t.Run(mode, func(t *testing.T) {
			r := newPushRuleRepo(t, "main")
			jobBranch, dir := r.jobDir(mode)
			r.write(dir, "work.txt", "w\n")
			res, err := r.endTurn(dir)
			if err != nil {
				t.Fatalf("end of turn: %v", err)
			}
			if res.BranchName != jobBranch || r.remoteRef(jobBranch) != r.git(dir, "rev-parse", "HEAD") {
				t.Fatalf("remote %s = %.7s (result %q), want the work", jobBranch, r.remoteRef(jobBranch), res.BranchName)
			}
			if upstream := r.git(dir, "rev-parse", "--abbrev-ref", "@{upstream}"); upstream != "origin/"+jobBranch {
				t.Errorf("upstream = %q, want origin/%s", upstream, jobBranch)
			}
			r.requireDefaultUntouched(r.base)

			r.git(r.seed, "fetch", "-q", r.remote, jobBranch)
			r.git(r.seed, "checkout", "-q", "-b", "other", "FETCH_HEAD")
			r.write(r.seed, "other.txt", "o\n")
			r.git(r.seed, "add", "other.txt")
			r.git(r.seed, "commit", "-q", "-m", "pushed by someone else")
			r.git(r.seed, "push", "-q", r.remote, "other:"+jobBranch)
			theirs := r.remoteRef(jobBranch)
			r.write(dir, "more.txt", "m\n")
			if _, err := r.endTurn(dir); err == nil {
				t.Error("a push that needs force went through")
			}
			if got := r.remoteRef(jobBranch); got != theirs {
				t.Errorf("remote %s moved from %.7s to %.7s", jobBranch, theirs, got)
			}
		})
	}
}

func TestNeverPushDefault_OtherDefaultBranchNames(t *testing.T) {
	for _, defaultBranch := range []string{"trunk", "release/v2"} {
		t.Run(defaultBranch, func(t *testing.T) {
			r := newPushRuleRepo(t, defaultBranch)
			jobBranch, dir := r.jobDir("shared clone")
			r.git(dir, "checkout", "-q", defaultBranch)
			r.write(dir, "work.txt", "w\n")

			res, err := r.endTurn(dir)
			if err != nil {
				t.Fatalf("end of turn: %v", err)
			}
			r.requireDefaultUntouched(r.base)
			r.requireWorkOnNewBranch(dir, res.BranchName, jobBranch, "work.txt")

			r.git(dir, "checkout", "-q", "-b", "main")
			r.write(dir, "on-main.txt", "m\n")
			res, err = r.endTurn(dir)
			if err != nil || res.BranchName != "main" || r.remoteRef("main") != r.git(dir, "rev-parse", "HEAD") {
				t.Errorf("a branch named main that is not the default: result %+v, err %v; want it pushed as main", res, err)
			}
		})
	}
}

func TestNeverPushDefault_PushURLDecidesTheDefault(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	jobBranch, dir := r.jobDir("shared clone")
	elsewhere := filepath.Join(t.TempDir(), "elsewhere.git")
	r.git("", "init", "-q", "--bare", "-b", "other", elsewhere)
	r.git(r.seed, "push", "-q", elsewhere, "main:other")
	r.git(dir, "config", "remote.origin.url", elsewhere)
	r.git(dir, "config", "remote.origin.pushurl", r.remote)
	r.git(dir, "checkout", "-q", "main")
	r.write(dir, "work.txt", "w\n")

	res, err := r.endTurn(dir)
	if err != nil {
		t.Fatalf("end of turn: %v", err)
	}
	r.requireDefaultUntouched(r.base)
	r.requireWorkOnNewBranch(dir, res.BranchName, jobBranch, "work.txt")
}

// While the remote names no default branch, nothing is pushed, not even the job's own branch: the work
// stays committed on a new branch of the job. Once the remote names its default again, that branch is pushed.
func TestNeverPushDefault_RemoteHidesItsDefault(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	jobBranch, dir := r.jobDir("shared clone")
	r.git(r.remote, "symbolic-ref", "HEAD", "refs/heads/unborn")
	r.git(dir, "checkout", "-q", "main")
	r.write(dir, "work.txt", "w\n")

	if _, err := r.endTurn(dir); !errors.Is(err, clients.ErrNotPushable) {
		t.Errorf("end of turn = %v, want ErrNotPushable", err)
	}
	r.requireDefaultUntouched(r.base)
	r.requireWorkKeptOnNewBranch(dir, jobBranch, "work.txt")
	moved := r.job
	if r.remoteRef(moved) != "" {
		t.Errorf("%s was pushed while the remote named no default branch", moved)
	}

	r.git(dir, "checkout", "-q", "-b", "develop")
	r.write(dir, "develop.txt", "d\n")
	if _, err := r.endTurn(dir); !errors.Is(err, clients.ErrNotPushable) {
		t.Errorf("end of turn on develop = %v, want ErrNotPushable", err)
	}
	if r.remoteRef("develop") != "" {
		t.Error("develop was pushed while the default branch was unknown")
	}
	r.requireWorkKeptOnNewBranch(dir, moved, "develop.txt")

	r.git(r.remote, "symbolic-ref", "HEAD", "refs/heads/main")
	stored := r.job
	r.write(dir, "more.txt", "m\n")
	again, err := r.endTurn(dir)
	if err != nil {
		t.Fatalf("turn once the remote names its default: %v", err)
	}
	if again.BranchName != stored {
		t.Errorf("the turn once the remote names its default saved on %q, want the job's stored branch %q", again.BranchName, stored)
	}
	r.requireDefaultUntouched(r.base)
	for _, file := range []string{"work.txt", "develop.txt", "more.txt"} {
		r.git(r.remote, "cat-file", "-e", "refs/heads/"+stored+":"+file)
	}
	if r.remoteRef("develop") != "" {
		t.Error("develop was pushed")
	}
}

func TestNeverPushDefault_RemoteUnreachable(t *testing.T) {
	r := newPushRuleRepo(t, "main")
	jobBranch, dir := r.jobDir("shared clone")
	r.git(dir, "checkout", "-q", "main")
	localMain := r.git(dir, "rev-parse", "main")
	r.write(dir, "work.txt", "w\n")
	if err := os.Rename(r.remote, r.remote+".gone"); err != nil {
		t.Fatal(err)
	}

	if _, err := r.endTurn(dir); err == nil {
		t.Error("end of turn with the remote gone: want the push to fail")
	}
	if got := r.git(dir, "rev-parse", "main"); got != localMain {
		t.Errorf("local main moved from %.7s to %.7s", localMain, got)
	}
	moved := r.git(dir, "branch", "--show-current")
	if !strings.HasPrefix(moved, "nairid/") || moved == jobBranch {
		t.Fatalf("the work stayed on %q, want a new nairid/ branch", moved)
	}
	r.git(dir, "cat-file", "-e", "HEAD:work.txt")
}

// checkPush returns what a push from dir would say about branch now.
func checkPush(client *clients.GitClient, dir, branch, jobBranch string) error {
	return client.LearnPushTarget(dir).Allows(dir, branch, jobBranch)
}

func TestCheckPushTarget(t *testing.T) {
	r := newPushRuleRepo(t, "trunk")
	client := r.uc.GetGitClient()
	const job = "nairid/brave-otter-20261202-101010"
	r.git(r.repo, "checkout", "-q", "-b", "previous")
	r.git(r.repo, "checkout", "-q", "trunk")
	for _, name := range []string{"trunk", "Trunk", "TRUNK", "+main", "-x", "a:b", "a*b", "a b", "tab\tname", "@{-1}", ""} {
		if err := checkPush(client, r.repo, name, job); !errors.Is(err, clients.ErrNotPushable) {
			t.Errorf("CheckPushTarget(%q) = %v, want ErrNotPushable", name, err)
		}
	}
	for _, name := range []string{"main", "master", job, "feature/x"} {
		if err := checkPush(client, r.repo, name, job); err != nil {
			t.Errorf("CheckPushTarget(%q) = %v, want nil", name, err)
		}
	}

	if err := os.Rename(r.remote, r.remote+".gone"); err != nil {
		t.Fatal(err)
	}
	r.git(r.repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/recorded")
	for _, name := range []string{"main", "master", "recorded", "trunk", "feature/x", "nairid/brave-otter-20261202-101011", "nairid/job-1"} {
		err := checkPush(client, r.repo, name, job)
		if !errors.Is(err, clients.ErrNotPushable) || !strings.Contains(err.Error(), "the default branch could not be checked") {
			t.Errorf("remote gone: CheckPushTarget(%q) = %v, want ErrNotPushable saying the default could not be checked", name, err)
		}
	}
	if err := checkPush(client, r.repo, job, job); err != nil {
		t.Errorf("remote gone: CheckPushTarget of the job's own branch = %v, want nil", err)
	}
	if err := checkPush(client, r.repo, "nairid/job-1", "nairid/job-1"); !errors.Is(err, clients.ErrNotPushable) {
		t.Errorf("remote gone: a job branch not named the way nairid names them = %v, want ErrNotPushable", err)
	}
}

func TestJobBranchNamesFollowTheRuleThePushCheckUses(t *testing.T) {
	uc := NewGitUseCase(nil, nil, nil)
	for range 200 {
		name, err := uc.generateRandomBranchName()
		if err != nil || !clients.IsJobBranchName(name) {
			t.Fatalf("generateRandomBranchName() = %q, %v; IsJobBranchName says no", name, err)
		}
	}
}
