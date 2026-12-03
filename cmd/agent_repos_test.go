package main

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nairid/clients"
	"nairid/internal/testsupport"
)

const (
	hostedAPIKey = "sys_test"
	// What GetRepositoryIdentifier gives for a hosted agent's clone.
	startRepoIdentifier = "github.com/acme/api.git"
	startRepoPath       = "/home/agentrunner/repos/acme/api"
	apiRepo             = "github.com/acme/api"
	webRepo             = "github.com/acme/web"
)

func repoListReply(repoURLs ...string) reply {
	entries := make([]string, 0, len(repoURLs))
	for _, repoURL := range repoURLs {
		entries = append(entries, `{"repo_url":"`+repoURL+`"}`)
	}
	return reply{http.StatusOK, `{"repos":[` + strings.Join(entries, ",") + `]}` + "\n"}
}

// repoListBackend answers the repo list with replies, one per call, the last one repeating. It counts every
// request it gets.
func repoListBackend(t *testing.T, replies ...reply) (string, *atomic.Int32) {
	t.Helper()
	calls := &atomic.Int32{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := int(calls.Add(1))
		if r.Method != http.MethodGet || r.URL.Path != "/api/agents/repos" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		replies[min(call, len(replies))-1].write(w)
	}))
	t.Cleanup(ts.Close)
	return ts.URL, calls
}

// recordRepoListSleeps makes the waits between tries instant and returns them.
func recordRepoListSleeps(t *testing.T) *[]time.Duration {
	t.Helper()
	slept := []time.Duration{}
	agentReposRetrySleep = func(d time.Duration) { slept = append(slept, d) }
	t.Cleanup(func() { agentReposRetrySleep = time.Sleep })
	return &slept
}

func repoNames(t *testing.T, client *clients.AgentsApiClient, repoPath, startRepo string) []string {
	t.Helper()
	var names []string
	for _, repo := range resolveAgentRepos(client, repoPath, startRepo) {
		names = append(names, repo.String())
	}
	return names
}

var threeTries = []time.Duration{time.Second, 2 * time.Second}

func TestResolveAgentRepos(t *testing.T) {
	over64KiB := reply{http.StatusOK, `{"repos":[{"repo_url":"` + apiRepo + `"},{"repo_url":"` + webRepo + `"}]` +
		strings.Repeat(" ", 64<<10) + `}`}
	serverError := reply{http.StatusInternalServerError, `{"error":"failed to get repos"}`}
	tests := []struct {
		name       string
		replies    []reply
		want       []string // nil: the agent keeps only its start repo
		wantCalls  int32
		wantSleeps []time.Duration
	}{
		{name: "an older backend's 404 is not asked again", replies: []reply{routeNotFound}, wantCalls: 1},
		{
			name:    "a 404 without a JSON body is an older backend too",
			replies: []reply{{http.StatusNotFound, `404 page not found`}}, wantCalls: 1,
		},
		{name: "an edge's 404 is an older backend too", replies: []reply{edgeNotFound}, wantCalls: 1},
		{
			name: "a 500 three times keeps the start repo", replies: []reply{serverError},
			wantCalls: 3, wantSleeps: threeTries,
		},
		{
			name: "a 500, then the list", replies: []reply{serverError, repoListReply(apiRepo, webRepo)},
			want: []string{"acme/api", "acme/web"}, wantCalls: 2, wantSleeps: threeTries[:1],
		},
		{name: "a dropped connection three times", replies: []reply{dropped}, wantCalls: 3, wantSleeps: threeTries},
		{name: "a refused key three times", replies: []reply{unauthorized}, wantCalls: 3, wantSleeps: threeTries},
		{
			name: "malformed JSON three times", replies: []reply{{http.StatusOK, `{"repos":[{"repo_url":`}},
			wantCalls: 3, wantSleeps: threeTries,
		},
		{
			name: "a JSON list instead of an object", replies: []reply{{http.StatusOK, `["` + webRepo + `"]`}},
			wantCalls: 3, wantSleeps: threeTries,
		},
		{
			name: "a list over 64 KiB is not read", replies: []reply{over64KiB},
			wantCalls: 3, wantSleeps: threeTries,
		},
		{name: "an empty list", replies: []reply{repoListReply()}, wantCalls: 1},
		{name: "an answer without a list", replies: []reply{{http.StatusOK, `{}`}}, wantCalls: 1},
		{name: "a list without the start repo", replies: []reply{repoListReply(webRepo)}, wantCalls: 1},
		{
			name:    "a list of two without the start repo",
			replies: []reply{repoListReply(webRepo, "github.com/acme/docs")}, wantCalls: 1,
		},
		{name: "a list of only the start repo", replies: []reply{repoListReply(apiRepo)}, wantCalls: 1},
		{
			name: "a list of two", replies: []reply{repoListReply(apiRepo, webRepo)},
			want: []string{"acme/api", "acme/web"}, wantCalls: 1,
		},
		{
			name: "the start repo stays first", replies: []reply{repoListReply(webRepo, apiRepo)},
			want: []string{"acme/api", "acme/web"}, wantCalls: 1,
		},
		{
			name: "the start repo is found in other upper and lower case", replies: []reply{
				repoListReply("github.com/acme/API", webRepo),
			},
			want: []string{"acme/api", "acme/web"}, wantCalls: 1,
		},
		{
			name: "a list of five", replies: []reply{repoListReply(
				apiRepo, webRepo, "github.com/acme/docs", "github.com/acme/infra", "github.com/acme/app",
			)},
			want: []string{"acme/api", "acme/web", "acme/docs", "acme/infra", "acme/app"}, wantCalls: 1,
		},
		{
			name: "a list of six", replies: []reply{repoListReply(
				apiRepo, webRepo, "github.com/acme/docs", "github.com/acme/infra", "github.com/acme/app",
				"github.com/acme/ops",
			)},
			wantCalls: 1,
		},
		{
			name: "a name that fails the check", replies: []reply{repoListReply(apiRepo, "github.com/acme/-web")},
			wantCalls: 1,
		},
		{
			name: "a name that could ping a channel", replies: []reply{repoListReply(apiRepo, "github.com/acme/<!channel>")},
			wantCalls: 1,
		},
		{name: "an empty name", replies: []reply{repoListReply(apiRepo, "")}, wantCalls: 1},
		{
			name: "a repo on another host", replies: []reply{repoListReply(apiRepo, "gitlab.com/acme/web")},
			wantCalls: 1,
		},
		{
			name:    "an address with a login",
			replies: []reply{repoListReply(apiRepo, "x-access-token:abc@github.com/acme/web")}, wantCalls: 1,
		},
		{
			name: "the same repo twice", replies: []reply{repoListReply(apiRepo, webRepo, webRepo)},
			wantCalls: 1,
		},
		{
			name: "the same repo in other case", replies: []reply{repoListReply(apiRepo, webRepo, "github.com/acme/WEB")},
			wantCalls: 1,
		},
		{
			name: "the start repo twice", replies: []reply{repoListReply(apiRepo, webRepo, apiRepo)},
			wantCalls: 1,
		},
		{
			name: "one owner spelled two ways", replies: []reply{repoListReply(apiRepo, "github.com/ACME/web")},
			wantCalls: 1,
		},
		{
			name: "a repo of another owner", replies: []reply{repoListReply(apiRepo, "github.com/globex/web")},
			wantCalls: 1,
		},
		{
			name: "the start repo after a repo of another owner", replies: []reply{
				repoListReply("github.com/globex/web", apiRepo, webRepo),
			},
			wantCalls: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			slept := recordRepoListSleeps(t)
			baseURL, calls := repoListBackend(t, tt.replies...)

			got := repoNames(t, clients.NewAgentsApiClient(hostedAPIKey, baseURL, "backend-bot"), startRepoPath,
				startRepoIdentifier)

			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("repos = %v, want %v", got, tt.want)
			}
			if calls.Load() != tt.wantCalls {
				t.Errorf("the backend was asked %d times, want %d", calls.Load(), tt.wantCalls)
			}
			if !reflect.DeepEqual(*slept, orNoWaits(tt.wantSleeps)) {
				t.Errorf("waits between tries = %v, want %v", *slept, tt.wantSleeps)
			}
		})
	}
}

func orNoWaits(sleeps []time.Duration) []time.Duration {
	if sleeps == nil {
		return []time.Duration{}
	}
	return sleeps
}

func TestResolveAgentRepos_EachTryIsBounded(t *testing.T) {
	slept := recordRepoListSleeps(t)
	agentReposTryTimeout = 50 * time.Millisecond
	t.Cleanup(func() { agentReposTryTimeout = 10 * time.Second })
	calls := &atomic.Int32{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	t.Cleanup(ts.Close)

	began := time.Now()
	got := repoNames(t, clients.NewAgentsApiClient(hostedAPIKey, ts.URL, "backend-bot"), startRepoPath,
		startRepoIdentifier)

	if got != nil || calls.Load() != 3 || !reflect.DeepEqual(*slept, threeTries) {
		t.Errorf("repos = %v after %d calls and waits %v, want none after 3 calls", got, calls.Load(), *slept)
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("three tries took %s, want each cut at %s", took, agentReposTryTimeout)
	}
}

// The key must never follow a redirect: Go's own client keeps the Authorization header on a redirect to
// another port of the same host.
func TestResolveAgentRepos_FollowsNoRedirect(t *testing.T) {
	recordRepoListSleeps(t)
	targetURL, targetCalls := repoListBackend(t, repoListReply(apiRepo, webRepo))
	redirects := &atomic.Int32{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirects.Add(1)
		http.Redirect(w, r, targetURL+r.URL.Path, http.StatusFound)
	}))
	t.Cleanup(ts.Close)

	got := repoNames(t, clients.NewAgentsApiClient(hostedAPIKey, ts.URL, "backend-bot"), startRepoPath,
		startRepoIdentifier)

	if got != nil || redirects.Load() != 3 {
		t.Errorf("repos = %v after %d redirects, want none after 3", got, redirects.Load())
	}
	if targetCalls.Load() != 0 {
		t.Errorf("the redirect target got %d requests, want none", targetCalls.Load())
	}
}

func TestResolveAgentRepos_OnlyAHostedKeyAsks(t *testing.T) {
	tests := []struct {
		apiKey    string
		wantCalls int32
	}{
		{apiKey: "sys_test", wantCalls: 1},
		{apiKey: "ccagent_test"},
		{apiKey: "nairid_test"},
		{apiKey: "eksecd_test"},
		{apiKey: "nr_test"},
		{apiKey: "managed_test"},
		{apiKey: "sys"},
		{apiKey: "SYS_test"},
		{apiKey: "Sys_test"},
		{apiKey: ""},
	}
	for _, tt := range tests {
		t.Run("key "+tt.apiKey, func(t *testing.T) {
			baseURL, calls := repoListBackend(t, repoListReply(apiRepo, webRepo))

			got := repoNames(t, clients.NewAgentsApiClient(tt.apiKey, baseURL, "backend-bot"), startRepoPath,
				startRepoIdentifier)

			if calls.Load() != tt.wantCalls {
				t.Errorf("%d requests, want %d", calls.Load(), tt.wantCalls)
			}
			if tt.wantCalls == 0 && got != nil {
				t.Errorf("repos = %v without a request, want none", got)
			}
		})
	}
}

func TestResolveAgentRepos_StartRepoInOtherCaseThanTheList(t *testing.T) {
	baseURL, calls := repoListBackend(t, repoListReply(apiRepo, webRepo))

	got := repoNames(t, clients.NewAgentsApiClient(hostedAPIKey, baseURL, "backend-bot"), startRepoPath,
		"github.com/Acme/api.git")

	if got != nil || calls.Load() != 1 {
		t.Errorf("repos = %v after %d calls, want none after 1: on a Mac Acme and acme are one folder",
			got, calls.Load())
	}
}

func TestResolveAgentRepos_NeverAsksWithoutAGitHubStartRepo(t *testing.T) {
	tests := []struct{ name, repoPath, startRepo string }{
		{name: "no --repo, though the folder is a repo", startRepo: startRepoIdentifier},
		{name: "a start repo that is not on GitHub", repoPath: startRepoPath, startRepo: "gitlab.com/acme/api"},
		{name: "a start repo without a name", repoPath: startRepoPath},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			baseURL, calls := repoListBackend(t, repoListReply(apiRepo, webRepo))

			got := repoNames(t, clients.NewAgentsApiClient(hostedAPIKey, baseURL, "backend-bot"), tt.repoPath,
				tt.startRepo)

			if got != nil || calls.Load() != 0 {
				t.Errorf("repos = %v after %d requests, want none and no request", got, calls.Load())
			}
		})
	}
}

// logLine is the one log line that holds text, or "".
func logLine(logs string, text string) string {
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line, text) {
			return line
		}
	}
	return ""
}

// The unit-test version of the local test: the new nairid with today's backend logs the call and starts
// with its one repo. Nothing is wrong there, so nothing is a warning.
func TestResolveAgentRepos_TodaysBackendLogsTheCallAndOneRepo(t *testing.T) {
	logs := testsupport.CaptureLog(t)
	baseURL, calls := repoListBackend(t, routeNotFound)

	got := repoNames(t, clients.NewAgentsApiClient(hostedAPIKey, baseURL, "backend-bot"), startRepoPath,
		startRepoIdentifier)

	if got != nil || calls.Load() != 1 {
		t.Errorf("repos = %v after %d calls, want none after 1", got, calls.Load())
	}
	for _, text := range []string{
		"Asking the backend for this agent's repos", "has no repo list, an older version: this agent keeps its one repo, acme/api",
	} {
		if line := logLine(logs.String(), text); !strings.Contains(line, "level=INFO") {
			t.Errorf("the log lacks %q at INFO:\n%s", text, logs.String())
		}
	}
	if strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("the log holds a warning:\n%s", logs.String())
	}
}

// A start repo that only the rules for two or more repos refuse works as before, so nothing is a warning.
func TestResolveAgentRepos_StartRepoNamedLikeADeviceIsNoWarning(t *testing.T) {
	logs := testsupport.CaptureLog(t)
	baseURL, calls := repoListBackend(t, repoListReply("github.com/acme/aux", webRepo))

	got := repoNames(t, clients.NewAgentsApiClient(hostedAPIKey, baseURL, "backend-bot"), startRepoPath,
		"github.com/acme/aux.git")

	if got != nil || calls.Load() != 0 {
		t.Errorf("repos = %v after %d requests, want none and no request", got, calls.Load())
	}
	if line := logLine(logs.String(), "Not asking the backend"); !strings.Contains(line, "level=INFO") {
		t.Errorf("the log lacks the line at INFO:\n%s", logs.String())
	}
	if strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("the log holds a warning:\n%s", logs.String())
	}
}

func TestResolveAgentRepos_LogsNeitherTheKeyNorTheBody(t *testing.T) {
	const apiKey = "sys_k3y-that-must-not-show"
	const bodyMarker = "body-that-must-not-show"
	tests := []struct {
		name  string
		reply reply
	}{
		{"an error", reply{http.StatusInternalServerError, bodyMarker}},
		{"malformed JSON", reply{http.StatusOK, `{"repos":"` + bodyMarker + `"}`}},
		{"a name that fails the check", repoListReply(apiRepo, "github.com/acme/"+bodyMarker+"!")},
		{"a name too long", repoListReply(apiRepo, "github.com/acme/"+strings.Repeat(bodyMarker, 10))},
		{"a repo of another owner", repoListReply(apiRepo, "github.com/"+bodyMarker+"/web")},
		{"a redirect", reply{http.StatusFound, bodyMarker}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recordRepoListSleeps(t)
			logs := testsupport.CaptureLog(t)
			baseURL, _ := repoListBackend(t, tt.reply)

			resolveAgentRepos(clients.NewAgentsApiClient(apiKey, baseURL, "backend-bot"), startRepoPath,
				startRepoIdentifier)

			for _, secret := range []string{apiKey, bodyMarker} {
				if strings.Contains(logs.String(), secret) {
					t.Errorf("the log holds %q:\n%s", secret, logs.String())
				}
			}
		})
	}
}
