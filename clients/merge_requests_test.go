package clients

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"nairid/internal/testsupport"
)

var gitLabProject = RepoAddress{Kind: RepoKindGitLab, Host: "gitlab.example.com", Path: "group/sub/project"}

// fakeGlabAnswering puts a glab first on PATH that prints answer and exits with exitCode. It writes down each run
// as the folder it ran in, a colon, and its arguments one per line, leaving out every argument of the form
// NAME=value. It returns where.
func fakeGlabAnswering(t *testing.T, answer string, exitCode int) string {
	t.Helper()
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	script := "#!/bin/sh\npwd >> '" + calls + "'\nfor arg in \"$@\"; do\n" +
		"  case \"$arg\" in *=*) case \"${arg%%=*}\" in ''|*[!A-Za-z0-9_]*) ;; *) continue ;; esac ;; esac\n" +
		"  printf '%s\\n' \"$arg\" >> '" + calls + "'\ndone\n" +
		"cat <<'EOF'\n" + answer + "\nEOF\nexit " + strconv.Itoa(exitCode) + "\n"
	testsupport.WriteScript(t, filepath.Join(bin, "glab"), script)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return calls
}

func glabRuns(t *testing.T, calls string) string {
	t.Helper()
	data, err := os.ReadFile(calls)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

const (
	commitA = "1111111111111111111111111111111111111111"
	commitB = "2222222222222222222222222222222222222222"
)

func TestGlabIsAskedOnlyForTheMergeRequestsOfTheProjectFromTheRootFolder(t *testing.T) {
	const branch = "nairid/fix 1&state=all"
	wantPath := func(state string) string {
		return "projects/group%2Fsub%2Fproject/merge_requests?source_branch=nairid%2Ffix+1%26state%3Dall&state=" + state + "&per_page=100"
	}
	client := NewGitClient()
	for name, c := range map[string]struct {
		ask   func() error
		state string
	}{
		"open, retried": {func() error {
			_, err := client.OpenMergeRequestOfBranchWithin(context.Background(), gitLabProject, branch)
			return err
		}, "opened"},
		"open, within": {func() error {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			_, err := client.OpenMergeRequestOfBranchWithin(ctx, gitLabProject, branch)
			return err
		}, "opened"},
		"all": {func() error {
			_, err := client.MergeRequestsOfBranchWithin(context.Background(), gitLabProject, branch)
			return err
		}, "all"},
		"any": {func() error {
			_, err := client.BranchHasMergeRequestWithin(context.Background(), gitLabProject, branch)
			return err
		}, "all"},
	} {
		t.Run(name, func(t *testing.T) {
			calls := fakeGlabAnswering(t, `[]`, 0)
			if err := c.ask(); err != nil {
				t.Fatal(err)
			}
			want := strings.Join([]string{string(filepath.Separator), "api", "--hostname", "gitlab.example.com", wantPath(c.state)}, "\n")
			if got := glabRuns(t, calls); got != want {
				t.Errorf("glab ran as\n%s\nwant\n%s", got, want)
			}
		})
	}
}

func TestNoBranchIsNeverLookedUp(t *testing.T) {
	calls := fakeGlabAnswering(t, `[]`, 0)
	client := NewGitClient()
	if _, err := client.OpenMergeRequestOfBranchWithin(context.Background(), gitLabProject, ""); err == nil {
		t.Errorf("open: no error")
	}
	if _, err := client.MergeRequestsOfBranchWithin(context.Background(), gitLabProject, ""); err == nil {
		t.Errorf("all: no error")
	}
	if _, err := client.BranchHasMergeRequestWithin(context.Background(), gitLabProject, ""); err == nil {
		t.Errorf("any: no error")
	}
	if runs := glabRuns(t, calls); runs != "" {
		t.Errorf("glab ran: %q", runs)
	}
}

func TestTheOpenMergeRequestOfTheBranch(t *testing.T) {
	fakeGlabAnswering(t, `[{"iid":7,"web_url":"https://gitlab.example.com/fork/project/-/merge_requests/7","created_at":"2026-12-02T10:00:00Z","state":"opened","source_project_id":9,"target_project_id":5},`+
		`{"iid":12,"web_url":"https://gitlab.example.com/group/sub/project/-/merge_requests/12","created_at":"2026-12-02T11:00:00.123Z","state":"opened","sha":"`+commitA+`","source_project_id":5,"target_project_id":5}]`, 0)
	mergeRequest, err := NewGitClient().OpenMergeRequestOfBranchWithin(context.Background(), gitLabProject, "nairid/fix")
	want := OpenPullRequest{Number: 12, URL: "https://gitlab.example.com/group/sub/project/-/merge_requests/12", CreatedAt: time.Date(2026, 12, 2, 11, 0, 0, 123e6, time.UTC)}
	if err != nil || mergeRequest == nil || mergeRequest.Number != want.Number || mergeRequest.URL != want.URL || !mergeRequest.CreatedAt.Equal(want.CreatedAt) {
		t.Fatalf("got %+v, %v; want %+v", mergeRequest, err, want)
	}
}

func TestAnOpenMergeRequestWithAnotherLinkIsNotTrusted(t *testing.T) {
	fakeGlabAnswering(t, `[{"iid":12,"web_url":"https://gitlab.example.com/group/sub/other/-/merge_requests/12","created_at":"2026-12-02T11:00:00Z","state":"opened","source_project_id":5,"target_project_id":5}]`, 0)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if mergeRequest, err := NewGitClient().OpenMergeRequestOfBranchWithin(ctx, gitLabProject, "nairid/fix"); err == nil || mergeRequest != nil {
		t.Fatalf("got %+v, %v; want an error", mergeRequest, err)
	}
}

func TestAMergeRequestFromAForkIsNeverTheJobs(t *testing.T) {
	fakeGlabAnswering(t, `[{"iid":7,"web_url":"https://gitlab.example.com/fork/project/-/merge_requests/7","created_at":"2026-12-02T10:00:00Z","state":"opened","source_project_id":9,"target_project_id":5}]`, 0)
	client := NewGitClient()
	if mergeRequest, err := client.OpenMergeRequestOfBranchWithin(context.Background(), gitLabProject, "nairid/fix"); err != nil || mergeRequest != nil {
		t.Errorf("open: got %+v, %v; want none", mergeRequest, err)
	}
	if mergeRequests, err := client.MergeRequestsOfBranchWithin(context.Background(), gitLabProject, "nairid/fix"); err != nil || len(mergeRequests) != 0 {
		t.Errorf("all: got %+v, %v; want none", mergeRequests, err)
	}
	if has, err := client.BranchHasMergeRequestWithin(context.Background(), gitLabProject, "nairid/fix"); err != nil || has {
		t.Errorf("any: got %v, %v; want false", has, err)
	}
}

func TestTheMergeRequestsOfTheBranchInGitHubsWords(t *testing.T) {
	fakeGlabAnswering(t, `[{"iid":3,"created_at":"2026-12-03T10:00:00Z","state":"opened","sha":"`+commitA+`","source_project_id":5,"target_project_id":5},`+
		`{"iid":2,"created_at":"2026-12-02T10:00:00Z","state":"merged","sha":"`+commitB+`","source_project_id":5,"target_project_id":5},`+
		`{"iid":1,"created_at":"2026-12-01T10:00:00Z","state":"closed","sha":"--upload-pack=x","source_project_id":5,"target_project_id":5},`+
		`{"iid":4,"created_at":"2026-12-01T10:00:00Z","state":"merged","sha":"`+commitA+`","source_project_id":9,"target_project_id":5}]`, 0)
	got, err := NewGitClient().MergeRequestsOfBranchWithin(context.Background(), gitLabProject, "nairid/fix")
	if err != nil {
		t.Fatal(err)
	}
	want := []BranchPullRequest{
		{Number: 3, State: "open", CreatedAt: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC), HeadCommit: commitA},
		{Number: 2, State: "merged", CreatedAt: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC), HeadCommit: commitB},
		{Number: 1, State: "closed", CreatedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i].Number != want[i].Number || got[i].State != want[i].State || !got[i].CreatedAt.Equal(want[i].CreatedAt) || got[i].HeadCommit != want[i].HeadCommit {
			t.Errorf("merge request %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestABranchWithAMergeRequestOfAnyState(t *testing.T) {
	fakeGlabAnswering(t, `[{"iid":2,"created_at":"2026-12-02T10:00:00Z","state":"closed","source_project_id":5,"target_project_id":5}]`, 0)
	if has, err := NewGitClient().BranchHasMergeRequestWithin(context.Background(), gitLabProject, "nairid/fix"); err != nil || !has {
		t.Errorf("got %v, %v; want true", has, err)
	}
}

func TestAGlabThatFailsGivesAnErrorAndNoMergeRequest(t *testing.T) {
	fakeGlabAnswering(t, `glab: 401 Unauthorized`, 1)
	client := NewGitClient()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if mergeRequest, err := client.OpenMergeRequestOfBranchWithin(ctx, gitLabProject, "nairid/fix"); err == nil || mergeRequest != nil {
		t.Errorf("open: got %+v, %v; want an error", mergeRequest, err)
	}
	if mergeRequests, err := client.MergeRequestsOfBranchWithin(ctx, gitLabProject, "nairid/fix"); err == nil || mergeRequests != nil {
		t.Errorf("all: got %+v, %v; want an error", mergeRequests, err)
	}
	if has, err := client.BranchHasMergeRequestWithin(ctx, gitLabProject, "nairid/fix"); err == nil || has {
		t.Errorf("any: got %v, %v; want an error", has, err)
	}
}

func TestOnlyTheExactLinkOfTheMergeRequestIsKept(t *testing.T) {
	const exact = "https://gitlab.example.com/group/sub/project/-/merge_requests/12"
	for link, kept := range map[string]bool{
		exact: true,
		"https://GitLab.Example.com/Group/Sub/Project/-/merge_requests/12":             true,
		"https://gitlab.other.com/group/sub/project/-/merge_requests/12":               false,
		"https://gitlab.example.com.evil.com/group/sub/project/-/merge_requests/12":    false,
		"https://gitlab.example.com:8443/group/sub/project/-/merge_requests/12":        false,
		"https://gitlab.example.com/group/sub/other/-/merge_requests/12":               false,
		"https://gitlab.example.com/group/sub/project-x/-/merge_requests/12":           false,
		"https://gitlab.example.com/group/sub/project/extra/-/merge_requests/12":       false,
		"https://gitlab.example.com/group/project/-/merge_requests/12":                 false,
		"https://user@gitlab.example.com/group/sub/project/-/merge_requests/12":        false,
		"https://user:secret@gitlab.example.com/group/sub/project/-/merge_requests/12": false,
		exact + ")":       false,
		exact + "]":       false,
		exact + "/":       false,
		exact + "#note_1": false,
		exact + "?x=1":    false,
		exact + " ":       false,
		exact + "\n":      false,
		exact + "3":       false,
		"https://gitlab.example.com/group/sub/project/-/merge_requests/":    false,
		"https://gitlab.example.com/group/sub/project/-/merge_requests/abc": false,
		"https://gitlab.example.com/group/sub/project/-/merge_requests/13":  false,
		"https://gitlab.example.com/group/sub/project/-/merge_requests/012": false,
		"https://gitlab.example.com/group/sub/project/merge_requests/12":    false,
		"https://gitlab.example.com/group/sub/project/-/pull/12":            false,
		"http://gitlab.example.com/group/sub/project/-/merge_requests/12":   false,
		" " + exact: false,
		"":          false,
	} {
		want := ""
		if kept {
			want = link
		}
		if got := MergeRequestLink(link, gitLabProject, 12); got != want {
			t.Errorf("MergeRequestLink(%q) = %q, want %q", link, got, want)
		}
	}
	if got := MergeRequestLink(exact, RepoAddress{}, 12); got != "" {
		t.Errorf("a link with no address was kept: %q", got)
	}
}

// Go folds KELVIN SIGN (U+212A) to k and LONG S (U+017F) to s, so a link with one of them could pass as the page of
// a project whose name holds a k or an s.
func TestALinkWithAByteThatIsNotASCIIIsNotKept(t *testing.T) {
	kits := RepoAddress{Kind: RepoKindGitLab, Host: "gitlab.example.com", Path: "kits/project"}
	for link, kept := range map[string]bool{
		"https://gitlab.example.com/kits/project/-/merge_requests/12":           true,
		"https://GitLab.Example.COM/KITS/Project/-/merge_requests/12":           true,
		"https://gitlab.example.com/\u212aits/project/-/merge_requests/12":      false,
		"https://gitlab.example.com/kit\u017f/project/-/merge_requests/12":      false,
		"https://gitlab.example.com/\u212ait\u017f/project/-/merge_requests/12": false,
		"https://gitlab.example.com/kits/project\u00a0/-/merge_requests/12":     false,
		"https://gitlab.example.com/kits/project/-/merge_requests/12\xff":       false,
	} {
		want := ""
		if kept {
			want = link
		}
		if got := MergeRequestLink(link, kits, 12); got != want {
			t.Errorf("MergeRequestLink(%q) = %q, want %q", link, got, want)
		}
	}
}

// fakeGlabWriting puts a glab first on PATH that writes stderr on its stderr, then stdout on its stdout, and
// exits 0.
func fakeGlabWriting(t *testing.T, stdout, stderr string) {
	t.Helper()
	bin := t.TempDir()
	for name, text := range map[string]string{"stdout": stdout, "stderr": stderr} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	testsupport.WriteScript(t, filepath.Join(bin, "glab"),
		"#!/bin/sh\ncat '"+filepath.Join(bin, "stderr")+"' >&2\ncat '"+filepath.Join(bin, "stdout")+"'\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// mergeRequestLookups asks for the merge requests of a branch in each of the four ways, and says what each found:
// the open merge request's number, the numbers of all of them, and whether there is any.
func mergeRequestLookups(t *testing.T) map[string]func() (string, error) {
	t.Helper()
	client := NewGitClient()
	open := func(ctx context.Context) (string, error) {
		mergeRequest, err := client.OpenMergeRequestOfBranchWithin(ctx, gitLabProject, "nairid/fix")
		if mergeRequest == nil {
			return "none", err
		}
		return strconv.Itoa(mergeRequest.Number), err
	}
	return map[string]func() (string, error){
		"open, retried": func() (string, error) { return open(context.Background()) },
		"open, within": func() (string, error) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			return open(ctx)
		},
		"all": func() (string, error) {
			mergeRequests, err := client.MergeRequestsOfBranchWithin(context.Background(), gitLabProject, "nairid/fix")
			var found []string
			for _, mergeRequest := range mergeRequests {
				found = append(found, strconv.Itoa(mergeRequest.Number)+" "+mergeRequest.State)
			}
			return strings.Join(found, ", "), err
		},
		"any": func() (string, error) {
			has, err := client.BranchHasMergeRequestWithin(context.Background(), gitLabProject, "nairid/fix")
			return strconv.FormatBool(has), err
		},
	}
}

const openMergeRequest12 = `{"iid":12,"web_url":"https://gitlab.example.com/group/sub/project/-/merge_requests/12","created_at":"2026-12-02T11:00:00Z","state":"opened","source_project_id":5,"target_project_id":5}`

// glab's answer is its stdout, which must be one JSON list and nothing else. A list anywhere else is not read.
func TestGlabsAnswerIsOneListOnStdoutAndNothingElse(t *testing.T) {
	for name, c := range map[string]struct{ stdout, stderr string }{
		"a message that holds []":   {`{"message":"[]"}`, ""},
		"a list and then more":      {`[] trailing [` + openMergeRequest12 + `]`, ""},
		"two lists":                 {"[]\n[" + openMergeRequest12 + "]", ""},
		"a list and then text":      {"[]\nx", ""},
		"null":                      {"null", ""},
		"nothing":                   {"", ""},
		"the list only on stderr":   {"", "[" + openMergeRequest12 + "]"},
		"text then a list":          {"glab: note [x]\n[" + openMergeRequest12 + "]", ""},
		"a list that is not closed": {"[" + openMergeRequest12, ""},
	} {
		t.Run(name, func(t *testing.T) {
			fakeGlabWriting(t, c.stdout, c.stderr)
			for lookup, ask := range mergeRequestLookups(t) {
				if found, err := ask(); err == nil {
					t.Errorf("%s: found %q, want a failed lookup", lookup, found)
				}
			}
		})
	}
	t.Run("one list, with white space around it and a note on stderr", func(t *testing.T) {
		fakeGlabWriting(t, "\n  ["+openMergeRequest12+"]  \n", "glab: a note [with brackets]\n")
		want := map[string]string{"open, retried": "12", "open, within": "12", "all": "12 open", "any": "true"}
		for lookup, ask := range mergeRequestLookups(t) {
			if found, err := ask(); err != nil || found != want[lookup] {
				t.Errorf("%s: found %q, %v, want %q", lookup, found, err, want[lookup])
			}
		}
	})
}

// What glab writes on stderr is still in the error, and the retry check still reads it.
func TestGlabsStderrIsInTheErrorAndTheRetryCheck(t *testing.T) {
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	testsupport.WriteScript(t, filepath.Join(bin, "glab"), "#!/bin/sh\necho run >> '"+calls+"'\n"+
		"if [ -f '"+filepath.Join(bin, "not-found")+"' ]; then echo '{\"message\":\"404 Project Not Found\"}'; echo 'glab: 404 Not Found (HTTP 404)' >&2; exit 1; fi\n"+
		"if [ ! -f '"+filepath.Join(bin, "tried")+"' ]; then : > '"+filepath.Join(bin, "tried")+"'; echo 'dial tcp 192.0.2.1:443: i/o timeout' >&2; exit 1; fi\n"+
		"echo '[]'\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	mergeRequest, err := NewGitClient().OpenMergeRequestOfBranchWithin(context.Background(), gitLabProject, "nairid/fix")
	if err != nil || mergeRequest != nil {
		t.Fatalf("got %+v, %v; want none after a retry", mergeRequest, err)
	}
	if runs := strings.Count(glabRuns(t, calls), "run"); runs != 2 {
		t.Errorf("glab ran %d times, want 2: once timed out on stderr, once answered", runs)
	}

	if err := os.WriteFile(filepath.Join(bin, "not-found"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for lookup, ask := range mergeRequestLookups(t) {
		if _, err := ask(); err == nil || !strings.Contains(err.Error(), "glab: 404 Not Found (HTTP 404)") {
			t.Errorf("%s: %v, want an error with what glab wrote on stderr", lookup, err)
		}
	}
}

// GitLab locks a merge request while it merges it: it is still open.
func TestALockedMergeRequestIsOpen(t *testing.T) {
	fakeGlabAnswering(t, `[{"iid":12,"created_at":"2026-12-02T11:00:00Z","state":"locked","source_project_id":5,"target_project_id":5},`+
		`{"iid":11,"created_at":"2026-12-02T10:00:00Z","state":"closed","source_project_id":5,"target_project_id":5}]`, 0)
	got, err := NewGitClient().MergeRequestsOfBranchWithin(context.Background(), gitLabProject, "nairid/fix")
	if err != nil || len(got) != 2 || got[0].Number != 12 || got[0].State != "open" || got[1].State != "closed" {
		t.Fatalf("got %+v, %v; want !12 open and !11 closed", got, err)
	}
}
