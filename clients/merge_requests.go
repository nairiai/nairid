package clients

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// gitLabMergeRequest is a merge request as GitLab's API gives it.
type gitLabMergeRequest struct {
	IID             int       `json:"iid"`
	WebURL          string    `json:"web_url"`
	CreatedAt       time.Time `json:"created_at"`
	State           string    `json:"state"`
	SHA             string    `json:"sha"`
	SourceProjectID int       `json:"source_project_id"`
	TargetProjectID int       `json:"target_project_id"`
}

// ofThisProject leaves out a merge request from a fork: a branch of the same name there is not this project's.
func (m gitLabMergeRequest) ofThisProject() bool {
	return m.IID > 0 && m.SourceProjectID == m.TargetProjectID
}

// gitLabLookupDir is where glab runs: in no repo, so it reads no repo's git settings.
var gitLabLookupDir = string(filepath.Separator)

var errNoBranchToLookUp = errors.New("there is no branch to look up")

// mergeRequestsPath is the one GitLab API path nairid asks: the merge requests whose source branch is branch in
// the project at address, in state "opened" or "all". The project's path is one piece, its slashes written %2F.
func mergeRequestsPath(address RepoAddress, branch, state string) string {
	return "projects/" + url.PathEscape(address.Path) + "/merge_requests?source_branch=" + url.QueryEscape(branch) +
		"&state=" + state + "&per_page=100"
}

// mergeRequestsCommand asks glab, as gh is asked, for the merge requests of branch. The host and the project are
// named on glab's command line, from address, never read from a repo.
func mergeRequestsCommand(ctx context.Context, address RepoAddress, branch, state string) *exec.Cmd {
	cmd := newRepoCommandContext(ctx, nil, "glab", "api", "--hostname", address.Host, mergeRequestsPath(address, branch, state))
	cmd.Dir = gitLabLookupDir
	return cmd
}

// glabRun runs glab and keeps what it wrote on stdout, its answer, apart from all it wrote.
type glabRun struct{ stdout []byte }

// run gives all glab wrote, stdout then stderr, which an error shows and the retry check reads.
func (r *glabRun) run(cmd *exec.Cmd) ([]byte, error) {
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	r.stdout = stdout.Bytes()
	return slices.Concat(stdout.Bytes(), stderr.Bytes()), err
}

// readMergeRequests reads glab's answer, which must be one JSON list, with white space around it and nothing else.
func readMergeRequests(stdout []byte, branch string) ([]gitLabMergeRequest, error) {
	answer := bytes.TrimSpace(stdout)
	if !bytes.HasPrefix(answer, []byte("[")) {
		return nil, fmt.Errorf("failed to read the MRs of %s: glab's answer is not a list", branch)
	}
	var mergeRequests []gitLabMergeRequest
	if err := json.Unmarshal(answer, &mergeRequests); err != nil {
		return nil, fmt.Errorf("failed to read the MRs of %s: %w", branch, err)
	}
	return mergeRequests, nil
}

// OpenMergeRequestOfBranchWithin is OpenPullRequestOfBranchWithin for a repo on GitLab: it asks GitLab once for
// the open merge request whose source branch is branch in the project at address. It is nil when there is none.
// When GitLab gives it another link than MergeRequestLink keeps, it is not trusted, and that is an error. A ctx
// that can end gets one try, with no retries after it.
func (g *GitClient) OpenMergeRequestOfBranchWithin(ctx context.Context, address RepoAddress, branch string) (*OpenPullRequest, error) {
	if branch == "" {
		return nil, errNoBranchToLookUp
	}
	cmd := mergeRequestsCommand(ctx, address, branch, "opened")
	var glab glabRun
	var output []byte
	var err error
	if ctx.Done() == nil {
		output, err = g.executeWithRetryInDirRunning(cmd, gitLabLookupDir, "look up the open MR of the job's branch", glab.run)
	} else {
		configureFetchProcessGroup(cmd, FetchOriginWaitDelay)
		output, err = glab.run(cmd)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to look up the open MR of %s: %w\nOutput: %s", branch, err, RedactURLCredentials(string(output)))
	}
	mergeRequests, err := readMergeRequests(glab.stdout, branch)
	if err != nil {
		return nil, err
	}
	for _, mergeRequest := range mergeRequests {
		if !mergeRequest.ofThisProject() {
			continue
		}
		link := MergeRequestLink(mergeRequest.WebURL, address, mergeRequest.IID)
		if link == "" {
			return nil, fmt.Errorf("GitLab gave the open MR !%d of %s a link that is not its page in %s", mergeRequest.IID, branch, address)
		}
		return &OpenPullRequest{Number: mergeRequest.IID, URL: link, CreatedAt: mergeRequest.CreatedAt}, nil
	}
	return nil, nil
}

// MergeRequestsOfBranchWithin is PullRequestsOfBranchWithin for a repo on GitLab: it asks GitLab once for the
// merge requests whose source branch is branch in the project at address, of every state, newest first. State is
// "open", "merged" or "closed", as on GitHub, and HeadCommit is the merge request's last commit. It is not
// retried, and gives up after PullRequestLookupTimeout or once parent ends.
func (g *GitClient) MergeRequestsOfBranchWithin(parent context.Context, address RepoAddress, branch string) ([]BranchPullRequest, error) {
	if branch == "" {
		return nil, errNoBranchToLookUp
	}
	ctx, cancel := context.WithTimeout(parent, PullRequestLookupTimeout)
	defer cancel()
	cmd := mergeRequestsCommand(ctx, address, branch, "all")
	configureFetchProcessGroup(cmd, time.Second)
	var glab glabRun
	output, err := glab.run(cmd)
	if err := parent.Err(); err != nil {
		return nil, fmt.Errorf("looking up the MRs of %s stopped: %w", branch, err)
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("looking up the MRs of %s took longer than %s", branch, PullRequestLookupTimeout)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to look up the MRs of %s: %w\nOutput: %s", branch, err, RedactURLCredentials(string(output)))
	}
	answered, err := readMergeRequests(glab.stdout, branch)
	if err != nil {
		return nil, err
	}
	var mergeRequests []BranchPullRequest
	for _, mergeRequest := range answered {
		if !mergeRequest.ofThisProject() {
			continue
		}
		mergeRequests = append(mergeRequests, BranchPullRequest{
			Number:     mergeRequest.IID,
			State:      stateInGitHubsWords(mergeRequest.State),
			CreatedAt:  mergeRequest.CreatedAt,
			HeadCommit: objectNameOrNone(mergeRequest.SHA),
		})
	}
	return mergeRequests, nil
}

// BranchHasMergeRequestWithin is BranchHasPullRequestWithin for a repo on GitLab: it asks GitLab once whether
// branch has a merge request in the project at address, open, merged or closed. It is not retried, and stops
// when ctx ends.
func (g *GitClient) BranchHasMergeRequestWithin(ctx context.Context, address RepoAddress, branch string) (bool, error) {
	if branch == "" {
		return false, errNoBranchToLookUp
	}
	cmd := mergeRequestsCommand(ctx, address, branch, "all")
	configureFetchProcessGroup(cmd, time.Second)
	var glab glabRun
	output, err := glab.run(cmd)
	if ctx.Err() != nil {
		return false, fmt.Errorf("looking up the MRs of %s took too long: %w", branch, ctx.Err())
	}
	if err != nil {
		return false, fmt.Errorf("failed to look up the MRs of %s: %w\nOutput: %s", branch, err, RedactURLCredentials(string(output)))
	}
	mergeRequests, err := readMergeRequests(glab.stdout, branch)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(mergeRequests, gitLabMergeRequest.ofThisProject), nil
}

// stateInGitHubsWords: GitLab's "opened" is GitHub's "open", and so is "locked", a merge request GitLab is merging
// right now; "merged" and "closed" are the same words.
func stateInGitHubsWords(state string) string {
	state = strings.ToLower(state)
	if state == "opened" || state == "locked" {
		return "open"
	}
	return state
}

// objectNameOrNone keeps a commit only when it is written as git writes one, so it never reaches git as an option.
func objectNameOrNone(commit string) string {
	if !isObjectName(commit) {
		return ""
	}
	return commit
}

// MergeRequestLink is link when it is exactly https://<host>/<path>/-/merge_requests/<number> of the project at
// address, host and path in any case of the letters A to Z. Any other link is "": on another host or project, with
// a login, with anything after the number, or with any byte that is not ASCII.
func MergeRequestLink(link string, address RepoAddress, number int) string {
	project, isWeb := strings.CutPrefix(link, "https://")
	project, isPage := strings.CutSuffix(project, "/-/merge_requests/"+strconv.Itoa(number))
	if number <= 0 || address.Host == "" || !isWeb || !isPage || !isASCII(link) ||
		lowerASCII(project) != lowerASCII(address.String()) {
		return ""
	}
	return link
}

func isASCII(text string) bool {
	for i := 0; i < len(text); i++ {
		if text[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// lowerASCII writes the letters A to Z in lower case and leaves every other byte as it is.
func lowerASCII(text string) string {
	lower := []byte(text)
	for i, b := range lower {
		if 'A' <= b && b <= 'Z' {
			lower[i] = b + 'a' - 'A'
		}
	}
	return string(lower)
}
