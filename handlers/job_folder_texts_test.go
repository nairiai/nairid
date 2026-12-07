package handlers

import (
	"fmt"
	"os/exec"
	"testing"

	"nairid/models"
	"nairid/usecases"
)

// A branch or repo name in a thread is shown only when it is a plain git name.
func TestJobFolderTextsNameOnlyPlainBranchesAndRepos(t *testing.T) {
	cases := []struct{ got, want string }{
		{fmt.Sprintf(repoWorkSavedText, branchInRepo("nairid/fix-login-20261203", "acme/api")),
			"Work saved on branch nairid/fix-login-20261203 in acme/api. No PR is open."},
		{fmt.Sprintf(repoWorkSavedText, branchInRepo("fix/<!here>", "acme/api")),
			"Work saved on another branch in acme/api. No PR is open."},
		{fmt.Sprintf(repoWorkSavedText, branchInRepo("@@@", "acme/api")),
			"Work saved on another branch in acme/api. No PR is open."},
		{fmt.Sprintf(repoWorkSavedText, branchInRepo("nairid/fix-login-20261203", "acme/<web>")),
			"Work saved on branch nairid/fix-login-20261203 in another repository. No PR is open."},
		{fmt.Sprintf(repoWorkSavedUncheckedText, branchInRepo("nairid/fix-login-20261203", "acme/api")),
			"Work saved on branch nairid/fix-login-20261203 in acme/api."},
		{fmt.Sprintf(repoWorkSavedUncheckedText, branchInRepo("fix/<!here>", "acme/<web>")),
			"Work saved on another branch in another repository."},
		{fmt.Sprintf(repoCouldNotSaveText, repoInText("acme/web"), "the push was refused"),
			"Nairi could not save the work in acme/web to GitHub: the push was refused. It is still in the agent's folder. Mention the agent in this thread and ask it to push the work."},
		{fmt.Sprintf(repoCouldNotSaveText, repoInText("acme/*web*"), "the push was refused"),
			"Nairi could not save the work in another repository to GitHub: the push was refused. It is still in the agent's folder. Mention the agent in this thread and ask it to push the work."},
		{fmt.Sprintf(jobEndedUnsavedText, joinWithAnd([]string{branchInRepo("nairid/x", "acme/api"), branchInRepo("y`z`", "acme/web")})),
			"Nairi could not save all the work of this job to GitHub before it ended. It is still in the agent's folder, on branch nairid/x in acme/api and another branch in acme/web."},
		{fmt.Sprintf(jobEndedFolderGoneText, joinWithAnd([]string{branchInRepo("nairid/x", "acme/<api>")})),
			"Nairi could not save all the work of this job to GitHub before it ended. What is left of it is still on the agent, on branch nairid/x in another repository."},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("\n got %q\nwant %q", c.got, c.want)
		}
	}
}

func TestTheCommitAddedLineOfAJobFolderNamesOnlyAPlainRepo(t *testing.T) {
	f := newJobFolderFixture(t)
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://github.com/acme/web.git"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	for repo, want := range map[string]string{
		"acme/web":   "New commit added: [abc1234](https://github.com/acme/web/commit/abc1234def) in acme/web [#7](https://github.com/acme/web/pull/7)",
		"acme/<web>": "New commit added: [abc1234](https://github.com/acme/web/commit/abc1234def) in another repository [#7](https://github.com/acme/web/pull/7)",
	} {
		got := f.handler.repoCommitAdded(repoSaved{
			repo:      models.JobRepo{Repo: repo, WorktreePath: dir},
			saved:     usecases.SavedWork{CommitHash: "abc1234def"},
			openPRURL: "https://github.com/acme/web/pull/7",
		})
		if got != want {
			t.Errorf("repo %q:\n got %q\nwant %q", repo, got, want)
		}
	}
}
