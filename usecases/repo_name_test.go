package usecases

import (
	"strings"
	"testing"
)

func mustParseRepoName(t *testing.T, identifier string) RepoName {
	t.Helper()
	name, err := ParseRepoName(identifier)
	if err != nil {
		t.Fatalf("ParseRepoName(%q): %v", identifier, err)
	}
	return name
}

func TestParseRepoName_TakesTheNamesBothSourcesGive(t *testing.T) {
	for identifier, want := range map[string]string{
		"github.com/acme/api":                            "acme/api",
		"github.com/acme/api.git":                        "acme/api",
		"GitHub.com/acme/api":                            "acme/api",
		"github.com/Acme-Corp/my_repo.v2":                "Acme-Corp/my_repo.v2",
		"github.com/acme/.github":                        "acme/.github",
		"github.com/acme_shortcode/api":                  "acme_shortcode/api",
		"github.com/" + strings.Repeat("a", 39) + "/api": strings.Repeat("a", 39) + "/api",
		"github.com/acme/" + strings.Repeat("r", 100):    "acme/" + strings.Repeat("r", 100),
	} {
		if got := mustParseRepoName(t, identifier).String(); got != want {
			t.Errorf("ParseRepoName(%q) = %q, want %q", identifier, got, want)
		}
	}
}

func TestParseRepoName_RefusesWhatCannotSafelyNameAFolder(t *testing.T) {
	for identifier, why := range map[string]string{
		"":                                               "empty",
		"acme/api":                                       "no host",
		"gitlab.com/acme/api":                            "not GitHub",
		"github.com/acme":                                "no repo",
		"github.com//api":                                "empty owner",
		"github.com/acme/":                               "empty repo",
		"github.com/acme/api/":                           "a slash at the end",
		"github.com/acme/api/extra":                      "a third part",
		"github.com/acme/../api":                         "a third part that climbs",
		"github.com/./api":                               "owner .",
		"github.com/../api":                              "owner ..",
		"github.com/acme/.":                              "repo .",
		"github.com/acme/..":                             "repo ..",
		"github.com/acme/.git":                           "repo .git",
		"github.com/acme/.GIT":                           ".git in capitals",
		"github.com/.git/api":                            "owner .git",
		"github.com/acme/api.git.git":                    "still .git after one is dropped",
		"github.com/acme/api.GIT":                        ".git in capitals at the end",
		"github.com/-acme/api":                           "owner starts with -",
		"github.com/acme/-api":                           "repo starts with -",
		"github.com/acme/api.":                           "a dot at the end, which Windows drops",
		"github.com/acme/con":                            "a Windows device",
		"github.com/acme/NUL.txt":                        "a Windows device with an extension",
		"github.com/LPT1/api":                            "a Windows device as owner",
		"github.com/acme/com0":                           "a Windows device with 0",
		"github.com/acme/a%2fb":                          "%-encoding",
		"github.com/acme/%2e%2e":                         "%-encoded ..",
		`github.com/acme/a\b`:                            "a backslash",
		"github.com/acme/a b":                            "a space",
		"github.com/acme/api ":                           "a space at the end",
		"github.com/acmé/api":                            "a letter that is not ASCII",
		"github.com/acme/ａpi":                            "a full-width letter",
		"github.com/acme/api\x00":                        "a NUL byte",
		"github.com/acme/a:b":                            "a colon",
		"github.com/acme/a\nb":                           "a new line",
		"https://github.com/acme/api":                    "a whole address",
		"github.com/" + strings.Repeat("a", 40) + "/api": "an owner longer than GitHub allows",
		"github.com/acme/" + strings.Repeat("r", 101):    "a repo longer than GitHub allows",
		"x-access-token:ghs_secret@github.com/acme/api":  "a login in front",
	} {
		if name, err := ParseRepoName(identifier); err == nil {
			t.Errorf("ParseRepoName(%q) = %q, want it refused: %s", identifier, name, why)
		}
	}
}

func TestParseRepoName_NeverShowsALoginInItsError(t *testing.T) {
	_, err := ParseRepoName("x-access-token:ghs_secret@github.com/acme/api")
	if err == nil || strings.Contains(err.Error(), "ghs_secret") {
		t.Errorf("error = %v, want a refusal that does not show the login", err)
	}
}

func TestCheckAgentRepos(t *testing.T) {
	api := mustParseRepoName(t, "github.com/acme/api")
	web := mustParseRepoName(t, "github.com/acme/web")
	for _, tc := range []struct {
		why   string
		names []RepoName
		ok    bool
	}{
		{"two repos of one owner", []RepoName{api, web}, true},
		{"two owners", []RepoName{api, mustParseRepoName(t, "github.com/other/api")}, true},
		{"one repo", []RepoName{api}, true},
		{"the same repo twice", []RepoName{api, api}, false},
		{"names that differ only in case", []RepoName{api, mustParseRepoName(t, "github.com/Acme/API")}, false},
		{"one owner spelled two ways", []RepoName{api, mustParseRepoName(t, "github.com/ACME/web")}, false},
		{"no repo", nil, false},
		{"a name that did not go through the check", []RepoName{api, {}}, false},
		{"six repos", []RepoName{
			api, web, mustParseRepoName(t, "github.com/acme/a"), mustParseRepoName(t, "github.com/acme/b"),
			mustParseRepoName(t, "github.com/acme/c"), mustParseRepoName(t, "github.com/acme/d"),
		}, false},
	} {
		if err := CheckAgentRepos(tc.names); (err == nil) != tc.ok {
			t.Errorf("%s: CheckAgentRepos = %v, want ok %v", tc.why, err, tc.ok)
		}
	}
}

func TestCheckJobFolderName(t *testing.T) {
	for _, jobID := range []string{"job_01JE5ZQK3M9V2X7Y8B4N6P1R0S", "j_1", "job-1", strings.Repeat("j", 128)} {
		if err := checkJobFolderName(jobID); err != nil {
			t.Errorf("checkJobFolderName(%q) = %v, want ok", jobID, err)
		}
	}
	for _, jobID := range []string{
		"", ".", "..", "../escape", "a/b", `a\b`, "-x", "job.1", "job_1.", "con", "COM1", "job%2f",
		"jöb", "job 1", strings.Repeat("j", 129),
	} {
		if err := checkJobFolderName(jobID); err == nil {
			t.Errorf("checkJobFolderName(%q) = nil, want it refused", jobID)
		}
	}
}
