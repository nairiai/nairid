//go:build !windows

package main

import (
	"os/exec"
	"slices"
	"testing"

	"nairid/clients"
	"nairid/core/env"
)

// agentNamesBefore are the names that nairid 0.0.145 gives an agent without NAIRI_AGENT_ID, after the origin of its
// home repo, for every address form that works there: the repository identifier, which is also the X-CCAGENT-REPO
// and X-AGENT-ID headers, and the folder its saved state is in. They were written down by running that code. A
// changed name would move the agent's saved state and could make it a new agent.
var agentNamesBefore = []struct{ address, identifier, namespace string }{
	{"https://github.com/acme/api", "github.com/acme/api", "github.com__acme__api"},
	{"https://github.com/acme/api.git", "github.com/acme/api", "github.com__acme__api"},
	{"https://github.example.com:8443/acme/api.git", "github.example.com:8443/acme/api", "github.example.com__8443__acme__api"},
	{"https://github.com:443/acme/api.git", "github.com:443/acme/api", "github.com__443__acme__api"},
	{"https://github.com/Acme/API.git", "github.com/Acme/API", "github.com__Acme__API"},
	{"https://GitHub.com/acme/api.git", "GitHub.com/acme/api", "GitHub.com__acme__api"},
	{"https://github.com/acme/api/", "github.com/acme/api/", "github.com__acme__api__"},
	{"https://github.com/acme/api.git/", "github.com/acme/api.git/", "github.com__acme__api.git__"},
	{"git@github.com:acme/api.git", "github.com/acme/api", "github.com__acme__api"},
	{"git@github.com:acme/api", "github.com/acme/api", "github.com__acme__api"},
	{"git@github.com:Acme/API.git", "github.com/Acme/API", "github.com__Acme__API"},
	{"https://x-access-token:FAKE_TOKEN@github.com/acme/api.git", "github.com/acme/api", "github.com__acme__api"},
	{"https://x-access-token:FAKE_TOKEN@github.com/acme/api", "github.com/acme/api", "github.com__acme__api"},
	{"https://someone:FAKE_PASSWORD@github.com/acme/api.git", "github.com/acme/api", "github.com__acme__api"},
	{"https://FAKE_TOKEN@github.com/acme/api.git", "github.com/acme/api", "github.com__acme__api"},
	{"https://github.acme.com/acme/api.git", "github.acme.com/acme/api", "github.acme.com__acme__api"},
	{"https://github.acme.com/acme/api", "github.acme.com/acme/api", "github.acme.com__acme__api"},
	{"https://x-access-token:FAKE_TOKEN@github.example.com:8443/acme/api.git", "github.example.com:8443/acme/api", "github.example.com__8443__acme__api"},
	{"https://gitlab.com/group/sub/project", "gitlab.com/group/sub/project", "gitlab.com__group__sub__project"},
	{"https://gitlab.com/group/sub/project.git", "gitlab.com/group/sub/project", "gitlab.com__group__sub__project"},
	{"https://gitlab.com/Group/Sub/Project", "gitlab.com/Group/Sub/Project", "gitlab.com__Group__Sub__Project"},
	{"https://GitLab.com/group/sub/project", "GitLab.com/group/sub/project", "GitLab.com__group__sub__project"},
	{"https://gitlab.com/group/sub/project/", "gitlab.com/group/sub/project/", "gitlab.com__group__sub__project__"},
	{"https://oauth2:FAKE_TOKEN@gitlab.com/group/sub/project.git", "gitlab.com/group/sub/project", "gitlab.com__group__sub__project"},
	{"https://gitlab.com/group/project.git", "gitlab.com/group/project", "gitlab.com__group__project"},
	{"https://gitlab.com/mirrors/github.com/acme/api.git", "gitlab.com/mirrors/github.com/acme/api", "gitlab.com__mirrors__github.com__acme__api"},
	{"https://gitlab.com.evil.com/group/project.git", "gitlab.com.evil.com/group/project", "gitlab.com.evil.com__group__project"},
	{"https://gitlab.acme.com/group/project.git", "gitlab.acme.com/group/project", "gitlab.acme.com__group__project"},
	{"https://gitlab.acme.com:8443/group/project.git", "gitlab.acme.com:8443/group/project", "gitlab.acme.com__8443__group__project"},
}

// repoWithOrigin makes a git repository whose origin is address, and a git client for it.
func repoWithOrigin(t *testing.T, address string) *clients.GitClient {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", address}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git := clients.NewGitClient()
	git.SetRepoPathProvider(func() string { return dir })
	return git
}

func TestAnAgentKeepsTheNameItHadBefore(t *testing.T) {
	isolateRepoContextTest(t, "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("NAIRI_AGENT_ID", "")
	t.Setenv("EKSEC_AGENT_ID", "")
	envManager, err := env.NewEnvManager()
	if err != nil {
		t.Fatal(err)
	}
	for _, before := range agentNamesBefore {
		identifier, err := repoWithOrigin(t, before.address).GetRepositoryIdentifier()
		if err != nil || identifier != before.identifier {
			t.Errorf("%s: the repository identifier is %q (%v), want %q", before.address, identifier, err, before.identifier)
			continue
		}
		namespace, err := env.ResolveInstanceNamespace(envManager, identifier)
		if err != nil || namespace != before.namespace {
			t.Errorf("%s: the saved state's folder is %q (%v), want %q", before.address, namespace, err, before.namespace)
		}
		headers := socketHandshakeHeaders("nairid_key", "ccagent_1", identifier, identifier)
		if !slices.Equal(headers["X-CCAGENT-REPO"], []string{before.identifier}) || !slices.Equal(headers["X-AGENT-ID"], []string{before.identifier}) {
			t.Errorf("%s: the headers name the agent %v and %v, want %q", before.address, headers["X-CCAGENT-REPO"], headers["X-AGENT-ID"], before.identifier)
		}
	}
}
