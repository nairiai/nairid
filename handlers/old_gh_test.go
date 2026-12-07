package handlers

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"nairid/internal/testsupport"
	"nairid/models"
)

// oldGhRefusal is what gh before 2.18 (here 2.4, Ubuntu 22.04's) prints on stderr, with exit status 1,
// when asked for the PR field headRefOid: gh's pkg/cmdutil/json_flags.go, fields sorted as Go sorts them.
const oldGhRefusal = `Unknown JSON field: "headRefOid"
Available fields:
  additions
  assignees
  author
  baseRefName
  body
  changedFiles
  closed
  closedAt
  comments
  commits
  createdAt
  deletions
  files
  headRefName
  headRepository
  headRepositoryOwner
  id
  isCrossRepository
  isDraft
  labels
  maintainerCanModify
  mergeCommit
  mergeStateStatus
  mergeable
  mergedAt
  mergedBy
  milestone
  number
  potentialMergeCommit
  projectCards
  reactionGroups
  reviewDecision
  reviewRequests
  reviews
  state
  statusCheckRollup
  title
  updatedAt
  url
`

const newGhLookup = "--state=all --json=number,state,createdAt,headRefOid,isCrossRepository"

// ghFor answers as GitHub would for a repo where branch has the PRs in branchPRs and the open ones in
// openPRs, and no other branch has a PR. An old gh refuses headRefOid and never prints it. Every gh call
// and every git ls-remote of a PR's ref is written down in calls.
func (r *freshBranchRepo) ghFor(branch string, oldGh bool, branchPRs, openPRs string) {
	r.t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		r.t.Fatal(err)
	}
	in := func(name string) string { return filepath.Join(r.ghDir, name) }
	if err := os.Remove(in("calls")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		r.t.Fatal(err)
	}
	r.prsOfBranch(branchPRs)
	r.openPRs(openPRs)
	refusal := ""
	if oldGh {
		refusal = "*headRefOid*) printf '%s' '" + oldGhRefusal + "' >&2; exit 1 ;;\n"
	}
	gh := "#!/bin/sh\necho \"$*\" >> '" + in("calls") + "'\n" +
		"case \"$*\" in\n" + refusal +
		"\"pr list --head=" + branch + " --state=all \"*) cat '" + in("branch-prs.json") + "' ;;\n" +
		"\"pr list --head=" + branch + " --state=open \"*) cat '" + in("prs.json") + "' ;;\n" +
		"\"pr list \"*) echo '[]' ;;\n" +
		"esac\n"
	testsupport.WriteScript(r.t, in("gh"), gh)
	git := "#!/bin/sh\ncase \"$*\" in *ls-remote*refs/pull/*) echo \"git $*\" >> '" + in("calls") + "' ;; esac\n" +
		"exec '" + realGit + "' \"$@\"\n"
	testsupport.WriteScript(r.t, in("git"), git)
}

// branchPRAnswer is gh's answer for PR 41 of a branch, opened now, with its last commit only for a gh
// that knows headRefOid.
func branchPRAnswer(state, head string, oldGh bool) string {
	headField := ""
	if !oldGh {
		headField = fmt.Sprintf(`"headRefOid":%q,`, head)
	}
	return fmt.Sprintf(`[{"number":41,"state":%q,"createdAt":%q,%s"isCrossRepository":false}]`, state, time.Now().UTC().Format(time.RFC3339), headField)
}

// followUps is what two follow-up turns of a job were given and where they ran, with branch names,
// commits and folders replaced by what they stand for, so two runs can be compared.
type followUps struct {
	Branches      []string
	PullRequestID string
	Messages      []string
	SystemPrompts []string
	Notices       [][]string
	GhCalls       []string
}

var (
	jobBranchInText = regexp.MustCompile(`nairid/[a-z0-9-]+-[0-9]{8}-[0-9]{6}`)
	commitInText    = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)
)

type prOnGitHub struct {
	name  string
	state string // gh's state of PR 41, "" for no PR
	// happen does to GitHub what happened to the PR of oldBranch since the first turn.
	happen func(r *freshBranchRepo, oldBranch string)
}

func runFollowUps(t *testing.T, maxConcurrency string, pr prOnGitHub, oldGh bool) followUps {
	r := newFreshBranchRepo(t, maxConcurrency)
	var second, third where
	r.agent.turns = []func(string){
		writeIn(t, "fix.txt"),
		func(dir string) { second.record(r)(dir); writeIn(t, "more.txt")(dir) },
		func(dir string) { third.record(r)(dir); writeIn(t, "last.txt")(dir) },
	}
	if pr.state != "" {
		openPRNow(r.safetyNetRepo, "41")
	}
	r.start("j1", "cmsg_1", models.AgentModeExecute)
	old := *r.job("j1")
	head := r.git(r.repo, "rev-parse", "refs/heads/"+old.BranchName)
	branchPRs, openPRs := `[]`, `[]`
	if pr.state != "" {
		r.git(r.remote, "update-ref", "refs/pull/41/head", head)
		branchPRs = branchPRAnswer(pr.state, head, oldGh)
	}
	if pr.state == "OPEN" {
		openPRs = `[{"number":41,"url":"https://github.com/acme/api/pull/41","createdAt":"` + time.Now().UTC().Format(time.RFC3339) + `","isCrossRepository":false}]`
	}
	pr.happen(r, old.BranchName)
	r.ghFor(old.BranchName, oldGh, branchPRs, openPRs)

	notices := [][]string{r.reply("j1", "cmsg_2"), r.reply("j1", "cmsg_3")}

	job := r.job("j1")
	fresh := job.BranchName
	same := func(text string) string {
		text = strings.ReplaceAll(text, old.BranchName, "<old branch>")
		if fresh != old.BranchName {
			text = strings.ReplaceAll(text, fresh, "<fresh branch>")
		}
		text = jobBranchInText.ReplaceAllString(text, "<another branch>")
		text = strings.ReplaceAll(text, filepath.Dir(r.repo), "<the test's folder>")
		return commitInText.ReplaceAllString(text, "<commit>")
	}
	got := followUps{Branches: []string{same(second.branch), same(third.branch), same(job.BranchName)}, PullRequestID: job.PullRequestID}
	r.agent.mu.Lock()
	for i := range r.agent.messages {
		got.Messages = append(got.Messages, same(r.agent.messages[i]))
		got.SystemPrompts = append(got.SystemPrompts, same(r.agent.systemPrompts[i]))
	}
	r.agent.mu.Unlock()
	for _, turn := range notices {
		var texts []string
		for _, notice := range turn {
			texts = append(texts, same(notice))
		}
		got.Notices = append(got.Notices, texts)
	}
	for _, call := range strings.Split(strings.TrimSpace(r.ghCalls()), "\n") {
		got.GhCalls = append(got.GhCalls, same(call))
	}
	return got
}

// A gh before 2.18 refuses the PR field headRefOid. The lookup before a follow-up then asks again without
// it, and from then on only without it, and reads a merged or closed PR's last commit from the PR's ref
// on GitHub. Every kind of PR gives the turns the same branch, the agent the same words and the thread
// the same text as a newer gh, whose commands do not change.
func TestAGhWithoutHeadRefOidGivesTheSameFollowUpsAsANewerGh(t *testing.T) {
	prs := []prOnGitHub{
		{"open PR", "OPEN", func(*freshBranchRepo, string) {}},
		{"merged PR", "MERGED", func(r *freshBranchRepo, oldBranch string) { r.advanceMain(oldBranch) }},
		{"squash-merged PR, branch deleted", "MERGED", func(r *freshBranchRepo, oldBranch string) {
			clone := r.t.TempDir()
			r.git(clone, "clone", "-q", r.remote, ".")
			r.git(clone, "merge", "-q", "--squash", "origin/"+oldBranch)
			r.git(clone, "commit", "-q", "-m", "Fix (#41)")
			r.git(clone, "push", "-q", "origin", "main")
			r.git(r.remote, "branch", "-q", "-D", oldBranch)
			r.git(r.repo, "fetch", "-q", "--prune", "origin")
		}},
		{"closed PR", "CLOSED", func(*freshBranchRepo, string) {}},
		{"no PR", "", func(*freshBranchRepo, string) {}},
	}
	for _, setup := range safetyNetSetups {
		for _, pr := range prs {
			t.Run(setup.name+", "+pr.name, func(t *testing.T) {
				var newer, older followUps
				t.Run("newer gh", func(t *testing.T) { newer = runFollowUps(t, setup.maxConcurrency, pr, false) })
				t.Run("gh 2.4", func(t *testing.T) { older = runFollowUps(t, setup.maxConcurrency, pr, true) })
				t.Logf("newer gh's calls: %q", newer.GhCalls)

				wantBranches := []string{"<old branch>", "<old branch>", "<old branch>"}
				if pr.state == "MERGED" || pr.state == "CLOSED" {
					wantBranches = []string{"<fresh branch>", "<fresh branch>", "<fresh branch>"}
					note := fmt.Sprintf("PR #41 was %s. You are on a fresh branch. The old branch was <old branch>.", strings.ToLower(pr.state))
					if len(newer.Messages) == 0 || !strings.Contains(newer.Messages[0], note) {
						t.Errorf("a newer gh's first follow-up was not told %q: %q", note, newer.Messages)
					}
				}
				if !reflect.DeepEqual(newer.Branches, wantBranches) {
					t.Errorf("with a newer gh the turns ran on %q, want %q", newer.Branches, wantBranches)
				}
				wantNewerCalls := []string{
					"pr list --head=<old branch> " + newGhLookup,
					"pr list --head=<old branch> --state=open --json=number,url,createdAt,isCrossRepository",
					"pr list --head=<old branch> " + newGhLookup,
					"pr list --head=<old branch> --state=open --json=number,url,createdAt,isCrossRepository",
				}
				if wantBranches[0] == "<fresh branch>" {
					wantNewerCalls = []string{
						"pr list --head=<old branch> " + newGhLookup,
						"pr list --head=<fresh branch> --state=open --json=number,url,createdAt,isCrossRepository",
						"pr list --head=<fresh branch> " + newGhLookup,
						"pr list --head=<fresh branch> --state=open --json=number,url,createdAt,isCrossRepository",
					}
				}
				if !reflect.DeepEqual(newer.GhCalls, wantNewerCalls) {
					t.Errorf("a newer gh was called\n%q\nwant\n%q", newer.GhCalls, wantNewerCalls)
				}

				wantOlderCalls := []string{"pr list --head=<old branch> " + newGhLookup}
				for i, call := range wantNewerCalls {
					wantOlderCalls = append(wantOlderCalls, strings.Replace(call, ",headRefOid", "", 1))
					if i == 0 && pr.state != "OPEN" && pr.state != "" {
						wantOlderCalls = append(wantOlderCalls, "git ls-remote -- origin refs/pull/41/head")
					}
				}
				if !reflect.DeepEqual(older.GhCalls, wantOlderCalls) {
					t.Errorf("gh 2.4 was called\n%q\nwant one refused call, then a newer gh's calls without headRefOid\n%q", older.GhCalls, wantOlderCalls)
				}
				older.GhCalls, newer.GhCalls = nil, nil
				if !reflect.DeepEqual(older, newer) {
					t.Errorf("gh 2.4 gave\n%#v\na newer gh gave\n%#v", older, newer)
				}
			})
		}
	}
}
