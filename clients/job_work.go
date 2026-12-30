package clients

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"nairid/core/log"
)

// FolderWork is what a job folder holds that is not on GitHub.
type FolderWork struct {
	Branch   string // "" when the folder is on no branch
	Dirty    bool   // files that are not committed
	Unpushed bool   // commits that no branch on origin has
}

func (w FolderWork) Unsaved() bool { return w.Dirty || w.Unpushed }

// FolderWorkIn reads, from git's standard output only, which branch dir is on and what of its work
// is not on GitHub. A commit counts as on GitHub when a remote-tracking branch of origin has it.
func (g *GitClient) FolderWorkIn(dir string) (FolderWork, error) {
	var work FolderWork
	branch, err := repoGitOutput(dir, "branch", "--show-current")
	if err != nil {
		return work, fmt.Errorf("failed to read the branch of %s: %w", dir, err)
	}
	work.Branch = branch
	status, err := repoGitOutput(dir, "status", "--porcelain", "--ignore-submodules=dirty")
	if err != nil {
		return work, fmt.Errorf("failed to read the status of %s: %w", dir, err)
	}
	work.Dirty = status != ""
	count, err := repoGitOutput(dir, "rev-list", "--count", "HEAD", "--not", "--remotes=origin")
	if err != nil {
		return work, fmt.Errorf("failed to count the commits of %s that are not on origin: %w", dir, err)
	}
	work.Unpushed = count != "0"
	return work, nil
}

// OriginHasBranchIn says whether the clone of dir has a remote-tracking branch of origin for branch, which a
// push or a fetch leaves. It asks no remote.
func (g *GitClient) OriginHasBranchIn(dir, branch string) bool {
	if branch == "" {
		return false
	}
	_, err := repoGitOutput(dir, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+branch)
	return err == nil
}

// PushedCommitWithWorkAfterIn is the commit branch is at in the clone of dir when origin's copy of branch, as
// the clone last saw it, is at the same commit, and that commit has in its history a commit made in a later
// second than after that origin's default branch, as the clone knows it, does not have. Otherwise it is "".
// Git dates commits to the second, so a commit of the second after itself is not counted. It asks no remote.
// It is "" when the clone does not know origin's default branch, and for the default branch itself.
func (g *GitClient) PushedCommitWithWorkAfterIn(dir, branch string, after time.Time) string {
	defaultBranch := g.DefaultBranchKnownLocally(dir)
	if branch == "" || after.IsZero() || defaultBranch == "" || strings.EqualFold(branch, defaultBranch) {
		return ""
	}
	local, err := repoGitOutput(dir, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	if err != nil {
		return ""
	}
	if origin, err := repoGitOutput(dir, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+branch); err != nil || origin != local {
		return ""
	}
	count, err := repoGitOutput(dir, "rev-list", "--count", "--max-age="+strconv.FormatInt(after.Unix()+1, 10),
		local, "--not", "refs/remotes/origin/"+defaultBranch, "--")
	if err != nil || count == "0" {
		return ""
	}
	return local
}

// BranchCommitOnOriginWithin asks origin once, with git ls-remote, for the commit branch is at there now. It
// is "" when origin has no such branch. It is not retried, and stops when ctx ends.
func (g *GitClient) BranchCommitOnOriginWithin(ctx context.Context, dir, branch string) (string, error) {
	ref := "refs/heads/" + branch
	cmd := newRepoCommandContext(ctx, nil, "git", "ls-remote", "--", "origin", ref)
	cmd.Dir = dir
	configureFetchProcessGroup(cmd, time.Second)
	stdout, all, err := stdoutAndAll(cmd)
	if ctx.Err() != nil {
		return "", fmt.Errorf("asking origin for branch %s took too long: %w", branch, ctx.Err())
	}
	if err != nil {
		return "", fmt.Errorf("git ls-remote failed: %w\nOutput: %s", err, RedactURLCredentials(string(all)))
	}
	for _, line := range strings.Split(string(stdout), "\n") {
		if commit, name, found := strings.Cut(strings.TrimSpace(line), "\t"); found && name == ref {
			return commit, nil
		}
	}
	return "", nil
}

// BranchHasPullRequestWithin asks GitHub once whether branch has a PR in this repository, open, merged or
// closed. A PR from a fork with a branch of the same name is not this repository's. It is not retried, and
// stops when ctx ends.
func (g *GitClient) BranchHasPullRequestWithin(ctx context.Context, dir, branch string) (bool, error) {
	cmd := newRepoCommandContext(ctx, nil, "gh", "pr", "list", "--head="+branch, "--state=all", "--json=number,isCrossRepository")
	cmd.Dir = dir
	configureFetchProcessGroup(cmd, time.Second)
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return false, fmt.Errorf("looking up the PRs of %s took too long: %w", branch, ctx.Err())
	}
	if err != nil {
		return false, fmt.Errorf("failed to look up the PRs of %s: %w\nOutput: %s", branch, err, RedactURLCredentials(string(output)))
	}
	start := bytes.IndexByte(output, '[')
	if start < 0 {
		return false, fmt.Errorf("failed to read the PRs of %s: no list in gh's answer", branch)
	}
	var pullRequests []OpenPullRequest
	if err := json.NewDecoder(bytes.NewReader(output[start:])).Decode(&pullRequests); err != nil {
		return false, fmt.Errorf("failed to read the PRs of %s: %w", branch, err)
	}
	return slices.ContainsFunc(pullRequests, func(pullRequest OpenPullRequest) bool {
		return !pullRequest.IsCrossRepository && pullRequest.Number > 0
	}), nil
}

// ErrBranchNotOnGitHub: the branch was not deleted because it has commits that are not on GitHub.
var ErrBranchNotOnGitHub = errors.New("the branch has commits that are not on GitHub")

// keptBranchesLogged: a kept branch is logged once per process, not at every clean-up.
var keptBranchesLogged sync.Map

// BranchHasCommitsNotOnOrigin reports whether branch has commits that no remote-tracking branch of
// origin has. When git cannot tell, it says yes, so the branch is kept.
func (g *GitClient) BranchHasCommitsNotOnOrigin(branch string) bool {
	if branch == "" {
		return false
	}
	count, err := repoGitOutput(g.getRepoPath(), "rev-list", "--count", "refs/heads/"+branch, "--not", "--remotes=origin")
	return err != nil || count != "0"
}

// ExecInDir runs git in dir and gives its standard output.
func (g *GitClient) ExecInDir(dir string, args ...string) (string, error) {
	return repoGitOutput(dir, args...)
}

// DefaultBranchKnownLocally is origin's default branch as the clone last saw it, without asking origin.
func (g *GitClient) DefaultBranchKnownLocally(dir string) string {
	ref, err := repoGitOutput(dir, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(ref, "origin/")
}

// SetAsideRefs holds work nairid moved out of a folder, one ref per piece of work:
// refs/nairid/set-aside/<owner>/<time>. Agents do not see it in `git stash list`.
const SetAsideRefs = "refs/nairid/set-aside/"

// SetAsideIn moves the files dir has that are not committed, untracked ones too, out of the folder
// and under SetAsideRefs for owner. The piece is a commit on top of HEAD, made with an index of its
// own, and its ref is written before anything leaves the folder. It reports false when there was
// nothing to move. The stash list, which agents use, is not touched.
func (g *GitClient) SetAsideIn(dir, owner string) (bool, error) {
	status, err := repoGitOutput(dir, "status", "--porcelain", "--ignore-submodules=dirty")
	if err != nil || status == "" {
		return false, err
	}
	commit, err := snapshotCommit(dir, "nairid set-aside "+owner)
	if err != nil {
		return false, err
	}
	ref := SetAsideRefs + owner + "/" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if _, err := repoGitOutput(dir, "update-ref", ref, commit); err != nil {
		return false, fmt.Errorf("failed to keep the set-aside work of %s: %w", owner, err)
	}
	if err := emptyFolder(dir); err != nil {
		if _, dropErr := repoGitOutput(dir, "update-ref", "-d", ref, commit); dropErr != nil {
			log.Warn("⚠️ Files of %s are both in the folder and under %s: %v", owner, ref, dropErr)
		}
		return false, err
	}
	return true, nil
}

// snapshotCommit records every file of dir that git would add, on top of HEAD, without changing the
// folder or its index.
func snapshotCommit(dir, message string) (string, error) {
	gitDir, err := repoGitOutput(dir, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", fmt.Errorf("failed to find the git folder: %w", err)
	}
	index := []string{"GIT_INDEX_FILE=" + filepath.Join(gitDir, "nairid-set-aside-index")}
	defer func() { _ = os.Remove(filepath.Join(gitDir, "nairid-set-aside-index")) }()
	if out, err := gitWithEnv(dir, index, "read-tree", "HEAD"); err != nil {
		return "", fmt.Errorf("git read-tree failed: %w\nOutput: %s", err, out)
	}
	if out, err := gitWithEnv(dir, index, "add", "--all"); err != nil {
		return "", fmt.Errorf("git add failed: %w\nOutput: %s", err, out)
	}
	tree, err := gitWithEnv(dir, index, "write-tree")
	if err != nil {
		return "", fmt.Errorf("git write-tree failed: %w\nOutput: %s", err, tree)
	}
	identity := []string{"GIT_AUTHOR_NAME=nairid", "GIT_AUTHOR_EMAIL=nairid@localhost", "GIT_COMMITTER_NAME=nairid", "GIT_COMMITTER_EMAIL=nairid@localhost"}
	commit, err := gitWithEnv(dir, identity, "commit-tree", tree, "-p", "HEAD", "-m", message)
	if err != nil {
		return "", fmt.Errorf("git commit-tree failed: %w\nOutput: %s", err, commit)
	}
	return commit, nil
}

// emptyFolder discards the tracked changes and the untracked files of dir. Ignored files stay.
func emptyFolder(dir string) error {
	if out, err := gitWithEnv(dir, nil, "reset", "--hard", "--quiet"); err != nil {
		return fmt.Errorf("git reset failed: %w\nOutput: %s", err, out)
	}
	if out, err := gitWithEnv(dir, nil, "clean", "-fd", "--quiet"); err != nil {
		return fmt.Errorf("git clean failed: %w\nOutput: %s", err, out)
	}
	return nil
}

func gitWithEnv(dir string, env []string, args ...string) (string, error) {
	cmd := newRepoCommandContext(context.Background(), env, "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// SetAsideWork is one piece of work kept under SetAsideRefs.
type SetAsideWork struct {
	Ref, Commit string
}

// SetAsideWorkOf lists the work kept for owner, oldest first.
func (g *GitClient) SetAsideWorkOf(dir, owner string) ([]SetAsideWork, error) {
	out, err := repoGitOutput(dir, "for-each-ref", "--sort=refname", "--format=%(refname) %(objectname)", SetAsideRefs+owner+"/")
	if err != nil {
		return nil, fmt.Errorf("failed to list the set-aside work of %s: %w", owner, err)
	}
	var found []SetAsideWork
	for _, line := range strings.Split(out, "\n") {
		if ref, commit, ok := strings.Cut(line, " "); ok {
			found = append(found, SetAsideWork{Ref: ref, Commit: commit})
		}
	}
	return found, nil
}

// PutBackIn applies a piece of set-aside work to dir as changes that are not committed. Its ref stays
// until ForgetSetAside. When it does not apply cleanly, the folder is left as git left it.
func (g *GitClient) PutBackIn(dir string, work SetAsideWork) error {
	if out, err := gitWithEnv(dir, nil, "cherry-pick", "--no-commit", work.Commit); err != nil {
		return fmt.Errorf("git cherry-pick failed: %w\nOutput: %s", err, out)
	}
	if out, err := gitWithEnv(dir, nil, "reset", "--quiet"); err != nil {
		return fmt.Errorf("git reset failed: %w\nOutput: %s", err, out)
	}
	return nil
}

// UndoPutBack brings dir back to HEAD after a put-back that did not apply cleanly. Only call it on a
// folder that held nothing else before.
func (g *GitClient) UndoPutBack(dir string) error {
	_, _ = gitWithEnv(dir, nil, "cherry-pick", "--quit")
	return emptyFolder(dir)
}

// ForgetSetAside drops a ref of set-aside work once its work is safe elsewhere.
func (g *GitClient) ForgetSetAside(dir string, work SetAsideWork) error {
	_, err := repoGitOutput(dir, "update-ref", "-d", work.Ref, work.Commit)
	return err
}

// OpenPullRequest is an open PR of a branch, as GitHub reports it.
type OpenPullRequest struct {
	Number            int       `json:"number"`
	URL               string    `json:"url"`
	CreatedAt         time.Time `json:"createdAt"`
	IsCrossRepository bool      `json:"isCrossRepository"`
}

// OpenPullRequestOfBranch asks GitHub once for the open PR whose head is branch in this repository.
// A PR from a fork with a branch of the same name is not this repository's. It returns nil when there
// is none.
func (g *GitClient) OpenPullRequestOfBranch(dir, branch string) (*OpenPullRequest, error) {
	return g.OpenPullRequestOfBranchWithin(context.Background(), dir, branch)
}

// OpenPullRequestOfBranchWithin is OpenPullRequestOfBranch stopped once ctx ends. A ctx that can end
// gets one try, with no retries after it.
func (g *GitClient) OpenPullRequestOfBranchWithin(ctx context.Context, dir, branch string) (*OpenPullRequest, error) {
	cmd := newRepoCommandContext(ctx, nil, "gh", "pr", "list", "--head="+branch, "--state=open", "--json=number,url,createdAt,isCrossRepository")
	cmd.Dir = dir
	var output []byte
	var err error
	if ctx.Done() == nil {
		output, err = g.executeWithRetryInDir(cmd, dir, "look up the open PR of the job's branch")
	} else {
		configureFetchProcessGroup(cmd, FetchOriginWaitDelay)
		output, err = cmd.CombinedOutput()
	}
	if err != nil {
		return nil, fmt.Errorf("failed to look up the open PR of %s: %w\nOutput: %s", branch, err, RedactURLCredentials(string(output)))
	}
	start := bytes.IndexByte(output, '[')
	if start < 0 {
		return nil, fmt.Errorf("failed to read the open PR of %s: no list in gh's answer", branch)
	}
	var pullRequests []OpenPullRequest
	if err := json.NewDecoder(bytes.NewReader(output[start:])).Decode(&pullRequests); err != nil {
		return nil, fmt.Errorf("failed to read the open PR of %s: %w", branch, err)
	}
	for _, pullRequest := range pullRequests {
		if !pullRequest.IsCrossRepository && pullRequest.Number > 0 {
			found := pullRequest
			return &found, nil
		}
	}
	return nil, nil
}

// LinkedPullRequest is what GitHub says about the PR behind a link.
type LinkedPullRequest struct {
	URL       string    `json:"url"`
	CreatedAt time.Time `json:"createdAt"`
	// ByThisLogin: the login gh uses here opened it.
	ByThisLogin bool `json:"viewerDidAuthor"`
}

const linkedPullRequestQuery = `query($url: URI!) { resource(url: $url) { ... on PullRequest { url createdAt viewerDidAuthor } } }`

// PullRequestAt asks GitHub once for the PR behind a link, open or not. dir only says where gh runs.
func (g *GitClient) PullRequestAt(ctx context.Context, dir, url string) (*LinkedPullRequest, error) {
	cmd := newRepoCommandContext(ctx, nil, "gh", "api", "graphql", "--hostname=github.com", "-f", "url="+url, "-f", "query="+linkedPullRequestQuery)
	cmd.Dir = dir
	configureFetchProcessGroup(cmd, FetchOriginWaitDelay)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("failed to look up %s: %w\nOutput: %s", url, err, RedactURLCredentials(string(output)))
	}
	var answer struct {
		Data struct {
			Resource LinkedPullRequest `json:"resource"`
		} `json:"data"`
	}
	start := max(bytes.IndexByte(output, '{'), 0)
	if err := json.NewDecoder(bytes.NewReader(output[start:])).Decode(&answer); err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", url, err)
	}
	if answer.Data.Resource.URL == "" {
		return nil, fmt.Errorf("failed to read %s: GitHub shows no PR there", url)
	}
	return &answer.Data.Resource, nil
}

func (p *OpenPullRequest) ID() string { return strconv.Itoa(p.Number) }

// BranchPullRequest is a PR of a branch in this repository, as GitHub reports it. State is "open",
// "merged" or "closed". HeadCommit is the PR's last commit, which GitHub keeps after the branch is gone.
// A gh before 2.18 does not know headRefOid; then HeadCommit is read from the PR's ref on GitHub, for a
// merged or closed PR only.
type BranchPullRequest struct {
	Number            int       `json:"number"`
	State             string    `json:"state"`
	CreatedAt         time.Time `json:"createdAt"`
	HeadCommit        string    `json:"headRefOid"`
	IsCrossRepository bool      `json:"isCrossRepository"`
}

// PullRequestLookupTimeout bounds the lookup that runs before a turn.
var PullRequestLookupTimeout = 30 * time.Second

// PullRequestsOfBranch asks GitHub once for the PRs whose head is branch in this repository, newest
// first. A PR from a fork is left out. It is not retried, and gives up after PullRequestLookupTimeout.
// When gh refuses headRefOid, it asks again without it, and does so from then on.
func (g *GitClient) PullRequestsOfBranch(dir, branch string) ([]BranchPullRequest, error) {
	return g.PullRequestsOfBranchWithin(context.Background(), dir, branch)
}

// PullRequestsOfBranchWithin is PullRequestsOfBranch that also stops once parent ends.
func (g *GitClient) PullRequestsOfBranchWithin(parent context.Context, dir, branch string) ([]BranchPullRequest, error) {
	ctx, cancel := context.WithTimeout(parent, PullRequestLookupTimeout)
	defer cancel()
	withoutHeadRefOid := g.ghKnowsNoHeadRefOid.Load()
	output, err := listPullRequestsOfBranch(ctx, dir, branch, withoutHeadRefOid)
	if err != nil && ctx.Err() == nil && !withoutHeadRefOid && ghRefusesHeadRefOid(output) {
		g.ghKnowsNoHeadRefOid.Store(true)
		log.Warn("⚠️ This gh is older than 2.18 and does not know the PR field headRefOid: from now on the last commit of a merged or closed PR is read with git ls-remote")
		withoutHeadRefOid = true
		output, err = listPullRequestsOfBranch(ctx, dir, branch, withoutHeadRefOid)
	}
	if err := parent.Err(); err != nil {
		return nil, fmt.Errorf("looking up the PRs of %s stopped: %w", branch, err)
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("looking up the PRs of %s took longer than %s", branch, PullRequestLookupTimeout)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to look up the PRs of %s: %w\nOutput: %s", branch, err, RedactURLCredentials(string(output)))
	}
	start := bytes.IndexByte(output, '[')
	if start < 0 {
		return nil, fmt.Errorf("failed to read the PRs of %s: no list in gh's answer", branch)
	}
	var answered []BranchPullRequest
	if err := json.NewDecoder(bytes.NewReader(output[start:])).Decode(&answered); err != nil {
		return nil, fmt.Errorf("failed to read the PRs of %s: %w", branch, err)
	}
	var pullRequests []BranchPullRequest
	for _, pullRequest := range answered {
		if pullRequest.IsCrossRepository || pullRequest.Number <= 0 {
			continue
		}
		pullRequest.State = strings.ToLower(pullRequest.State)
		pullRequests = append(pullRequests, pullRequest)
	}
	if withoutHeadRefOid {
		if err := addHeadCommitsOfEndedPullRequests(ctx, dir, pullRequests); err != nil {
			log.Warn("⚠️ Failed to read the last commit of the merged or closed PRs of %s: %v", branch, err)
		}
	}
	return pullRequests, nil
}

func listPullRequestsOfBranch(ctx context.Context, dir, branch string, withoutHeadRefOid bool) ([]byte, error) {
	fields := "--json=number,state,createdAt,headRefOid,isCrossRepository"
	if withoutHeadRefOid {
		fields = "--json=number,state,createdAt,isCrossRepository"
	}
	cmd := newRepoCommandContext(ctx, nil, "gh", "pr", "list", "--head="+branch, "--state=all", fields)
	cmd.Dir = dir
	configureFetchProcessGroup(cmd, time.Second)
	return cmd.CombinedOutput()
}

// ghRefusesHeadRefOid says whether output is gh's refusal of the field headRefOid, which a gh before
// 2.18 does not know. Its text, from gh's pkg/cmdutil/json_flags.go, has been the same since gh 1.9.
func ghRefusesHeadRefOid(output []byte) bool {
	return bytes.Contains(output, []byte(`Unknown JSON field: "headRefOid"`))
}

// addHeadCommitsOfEndedPullRequests sets the HeadCommit of each merged or closed PR to the commit of
// refs/pull/<number>/head on origin, where GitHub keeps a PR's last commit, also after its branch is
// gone. One git ls-remote asks for all of them. On a failure HeadCommit stays empty, and the branch's
// commits then count as on GitHub only where a branch of origin holds them.
func addHeadCommitsOfEndedPullRequests(ctx context.Context, dir string, pullRequests []BranchPullRequest) error {
	args := []string{"ls-remote", "--", "origin"}
	for _, pullRequest := range pullRequests {
		if pullRequest.State == "merged" || pullRequest.State == "closed" {
			args = append(args, pullRequestHeadRef(pullRequest.Number))
		}
	}
	if len(args) == 3 {
		return nil
	}
	cmd := newRepoCommandContext(ctx, nil, "git", args...)
	cmd.Dir = dir
	configureFetchProcessGroup(cmd, time.Second)
	stdout, all, err := stdoutAndAll(cmd)
	if err != nil {
		return fmt.Errorf("git ls-remote failed: %w\nOutput: %s", err, RedactURLCredentials(string(all)))
	}
	heads := map[string]string{}
	for _, line := range strings.Split(string(stdout), "\n") {
		commit, ref, found := strings.Cut(strings.TrimSpace(line), "\t")
		if found && commit != "" && strings.Trim(commit, "0123456789abcdef") == "" {
			heads[ref] = commit
		}
	}
	for i, pullRequest := range pullRequests {
		if pullRequest.State == "merged" || pullRequest.State == "closed" {
			pullRequests[i].HeadCommit = heads[pullRequestHeadRef(pullRequest.Number)]
		}
	}
	return nil
}

func pullRequestHeadRef(number int) string {
	return "refs/pull/" + strconv.Itoa(number) + "/head"
}

// CommitsNotOnGitHub counts the commits of branch that no branch of origin holds, as git last saw
// origin, and that are not in the history of keptByGitHub (commits GitHub keeps, like a PR's last
// commit; one git does not have is skipped). Without ownCopy, origin's copy of branch itself does not count.
func (g *GitClient) CommitsNotOnGitHub(dir, branch string, ownCopy bool, keptByGitHub ...string) (int, error) {
	args := []string{"rev-list", "--count", "--ignore-missing", "refs/heads/" + branch, "--not"}
	if !ownCopy {
		args = append(args, "--exclude=origin/"+branch)
	}
	args = append(args, "--remotes=origin")
	for _, commit := range keptByGitHub {
		if commit != "" {
			args = append(args, commit)
		}
	}
	count, err := repoGitOutput(dir, args...)
	if err != nil {
		return 0, fmt.Errorf("failed to count the commits of %s that are not on GitHub: %w", branch, err)
	}
	return strconv.Atoi(count)
}

// CheckoutNewBranchFromOrigin makes branch at origin's base in dir and switches dir to it. The new
// branch has no link to origin, and no other branch changes. Git refuses rather than overwrite a file
// it does not track, also an ignored one.
func (g *GitClient) CheckoutNewBranchFromOrigin(dir, branch, base string) error {
	cmd := newRepoCommand("git", "checkout", "--no-overwrite-ignore", "--no-track", "-b", branch, "refs/remotes/origin/"+base, "--")
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git checkout failed: %w\nOutput: %s", err, RedactURLCredentials(string(output)))
	}
	return nil
}

// KeptRefs holds commits of the local default branch that were not on GitHub when nairid reset it.
const KeptRefs = "refs/nairid/kept/"

// KeepCommitsNotOnOrigin runs right before the repository's local branch is reset to origin's. When the
// branch has commits that are not on GitHub, a ref under KeptRefs keeps them. A branch that matches
// origin's, read from the repository's files, costs no git call.
func (g *GitClient) KeepCommitsNotOnOrigin(branch string) {
	repo := g.getRepoPath()
	local, localFound := refInFiles(repo, "refs/heads/"+branch)
	if localFound {
		if remote, found := refInFiles(repo, "refs/remotes/origin/"+branch); found && remote == local {
			return
		}
	}
	if !g.BranchHasCommitsNotOnOrigin(branch) {
		return
	}
	commit, err := repoGitOutput(repo, "rev-parse", "--verify", "refs/heads/"+branch)
	if err != nil {
		log.Error("❌ Commits on %s are not on GitHub and could not be read before the reset: %v", branch, err)
		return
	}
	ref := KeptRefs + time.Now().UTC().Format("20060102-150405") + "-" + commit[:min(7, len(commit))]
	if _, err := repoGitOutput(repo, "update-ref", ref, commit); err != nil {
		log.Error("❌ Commits on %s are not on GitHub and could not be kept before the reset: %v", branch, err)
		return
	}
	log.Warn("📌 Commits on %s that are not on GitHub are kept under %s", branch, ref)
}

// KeepHeadIn keeps the commit dir is on under KeptRefs, so commits on no branch outlive the folder.
func (g *GitClient) KeepHeadIn(dir string) error {
	commit, err := repoGitOutput(dir, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return fmt.Errorf("failed to read the commit of %s: %w", dir, err)
	}
	ref := KeptRefs + time.Now().UTC().Format("20060102-150405") + "-" + commit[:min(7, len(commit))]
	if _, err := repoGitOutput(dir, "update-ref", ref, commit); err != nil {
		return fmt.Errorf("failed to keep the commit of %s: %w", dir, err)
	}
	log.Warn("📌 Commits on no branch in %s that are not on GitHub are kept under %s", dir, ref)
	return nil
}

// refInFiles reads a ref of the repository at repo from its files, without running git. found is false
// when the ref is not stored there in a form this reads.
func refInFiles(repo, ref string) (commit string, found bool) {
	gitDir := filepath.Join(repo, ".git")
	if content, err := os.ReadFile(filepath.Join(gitDir, filepath.FromSlash(ref))); err == nil {
		commit = strings.TrimSpace(string(content))
		return commit, isObjectName(commit)
	}
	packed, err := os.ReadFile(filepath.Join(gitDir, "packed-refs"))
	if err != nil {
		return "", false
	}
	for _, line := range strings.Split(string(packed), "\n") {
		if strings.HasSuffix(line, " "+ref) {
			commit = strings.TrimSuffix(line, " "+ref)
			return commit, isObjectName(commit)
		}
	}
	return "", false
}

func isObjectName(name string) bool {
	if len(name) != 40 && len(name) != 64 {
		return false
	}
	return strings.Trim(name, "0123456789abcdef") == ""
}
