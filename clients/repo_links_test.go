package clients

import "testing"

func TestWithoutLoginLeavesOutALoginOfAnyForm(t *testing.T) {
	for address, want := range map[string]string{
		"https://x-access-token:FAKE@github.com/acme/api":           "https://github.com/acme/api",
		"https://oauth2:FAKE@gitlab.com/group/sub/project":          "https://gitlab.com/group/sub/project",
		"https://someone:FAKE@gitlab.com/group/project":             "https://gitlab.com/group/project",
		"https://FAKE@gitlab.com/group/project":                     "https://gitlab.com/group/project",
		"https://someone:FA@KE@gitlab.com/group/project":            "https://gitlab.com/group/project",
		"https://someone:FA(KE)@gitlab.com/group/project":           "https://gitlab.com/group/project",
		"https://oauth2:FAKE@gitlab.example.com:8443/group/project": "https://gitlab.example.com:8443/group/project",
		"http://oauth2:FAKE@gitlab.com/group/project":               "http://gitlab.com/group/project",
		"ssh://oauth2:FAKE@gitlab.com/group/project":                "ssh://gitlab.com/group/project",
		"https://oauth2:FAKE@gitlab.com":                            "https://gitlab.com",
		"https://github.com/acme/api":                               "https://github.com/acme/api",
		"https://github.com/acme/api/commit/abc1234":                "https://github.com/acme/api/commit/abc1234",
		"https://gitlab.com/group/project/-/merge_requests/12":      "https://gitlab.com/group/project/-/merge_requests/12",
		"https://medium.com/@someone/post":                          "https://medium.com/@someone/post",
		"https://gitlab.com/group/project?from=a@b":                 "https://gitlab.com/group/project?from=a@b",
		"git@github.com:acme/api":                                   "git@github.com:acme/api",
		"/srv/git/acme/api":                                         "/srv/git/acme/api",
		"":                                                          "",
	} {
		if got := WithoutLogin(address); got != want {
			t.Errorf("WithoutLogin(%q) = %q, want %q", address, got, want)
		}
	}
}

func TestLinksWithoutLoginCleansEveryLinkInAText(t *testing.T) {
	for text, want := range map[string]string{
		"New commit added: [abc1234](https://oauth2:FAKE@gitlab.com/group/project/commit/abc1234)":                                                "New commit added: [abc1234](https://gitlab.com/group/project/commit/abc1234)",
		"New commit added: [abc1234](https://x-access-token:FAKE@github.com/acme/api/commit/abc1234) in [#4](https://github.com/acme/api/pull/4)": "New commit added: [abc1234](https://github.com/acme/api/commit/abc1234) in [#4](https://github.com/acme/api/pull/4)",
		"two: https://a:FAKE@gitlab.com/g/p and https://FAKE@github.com/o/r.":                                                                     "two: https://gitlab.com/g/p and https://github.com/o/r.",
		"a raw at: https://someone:FA@KE@gitlab.com/g/p":                                                                                          "a raw at: https://gitlab.com/g/p",
		"no path: <https://oauth2:FAKE@gitlab.com>":                                                                                               "no path: <https://gitlab.com>",
		"ssh: ssh://oauth2:FAKE@gitlab.com/g/p":                                                                                                   "ssh: ssh://gitlab.com/g/p",
	} {
		if got := LinksWithoutLogin(text); got != want {
			t.Errorf("LinksWithoutLogin(%q) =\n%q, want\n%q", text, got, want)
		}
	}
	for _, text := range []string{
		"Agent opened a [pull request](https://github.com/acme/api/pull/12)",
		"New commit added: [abc1234](https://github.com/acme/api/commit/abc1234def) in [#12](https://github.com/acme/api/pull/12)",
		"New commit added: [abc1234](https://github.com/acme/api/commit/abc1234def) in acme/web [#4](https://github.com/acme/web/pull/4)",
		"Work saved on branch nairid/fix-login-20261203. No PR is open. This agent runs in secure mode, so it cannot push or open PRs by itself. How to allow it: https://nairi.ai/docs/help/secure-mode-pull-requests",
		"Mail ana@example.com about https://github.com/acme/api.",
		"See https://medium.com/@someone/post and https://www.npmjs.com/package/@scope/name",
		"[x](https://github.com)@someone",
		"git@github.com:acme/api.git",
		"",
	} {
		if got := LinksWithoutLogin(text); got != text {
			t.Errorf("LinksWithoutLogin(%q) = %q, want it as it is", text, got)
		}
	}
}
