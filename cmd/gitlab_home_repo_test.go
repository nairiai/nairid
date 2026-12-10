//go:build !windows

package main

import (
	"testing"

	"nairid/clients"
	"nairid/core/env"
)

func TestAnSSHAddressOnGitLabNamesTheAgentAsItsWebAddressDoes(t *testing.T) {
	isolateRepoContextTest(t, "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("NAIRI_AGENT_ID", "")
	t.Setenv("EKSEC_AGENT_ID", "")
	envManager, err := env.NewEnvManager()
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range []string{
		"https://gitlab.com/group/sub/project",
		"git@gitlab.com:group/sub/project.git",
		"git@gitlab.com:group/sub/project",
		"ssh://git@gitlab.com/group/sub/project.git",
		"ssh://git@gitlab.com:22/group/sub/project",
	} {
		identifier, err := repoWithOrigin(t, address).GetRepositoryIdentifier()
		if err != nil || identifier != "gitlab.com/group/sub/project" {
			t.Errorf("%s: the repository identifier is %q (%v), want gitlab.com/group/sub/project", address, identifier, err)
			continue
		}
		if namespace, err := env.ResolveInstanceNamespace(envManager, identifier); err != nil || namespace != "gitlab.com__group__sub__project" {
			t.Errorf("%s: the saved state's folder is %q (%v)", address, namespace, err)
		}
	}
}

func TestTheHomeRepoIsReadAtStart(t *testing.T) {
	isolateRepoContextTest(t, "")
	gitLab := func(host, path string) clients.RepoAddress {
		return clients.RepoAddress{Kind: clients.RepoKindGitLab, Host: host, Path: path}
	}
	for address, want := range map[string]clients.RepoAddress{
		"https://gitlab.com/group/sub/project.git":                   gitLab("gitlab.com", "group/sub/project"),
		"https://oauth2:FAKE_TOKEN@gitlab.com/group/sub/project.git": gitLab("gitlab.com", "group/sub/project"),
		"git@gitlab.com:group/sub/project.git":                       gitLab("gitlab.com", "group/sub/project"),
		"https://x-access-token:FAKE_TOKEN@github.com/acme/api.git":  {Kind: clients.RepoKindOther, Host: "github.com", Path: "acme/api"},
		"git@github.com:acme/api.git":                                {Kind: clients.RepoKindOther, Host: "github.com", Path: "acme/api"},
		"https://github.acme.com/acme/api.git":                       {Kind: clients.RepoKindOther, Host: "github.acme.com", Path: "acme/api"},
		"https://gitlab.com/group/../project.git":                    {},
		"https://gitlab.com/project.git":                             {},
	} {
		if got := readHomeRepo(repoWithOrigin(t, address)); got != want {
			t.Errorf("%s: the home repo is %+v, want %+v", address, got, want)
		}
	}
	git := clients.NewGitClient()
	git.SetRepoPathProvider(t.TempDir)
	if got := readHomeRepo(git); got != (clients.RepoAddress{}) {
		t.Errorf("a folder that is not a repository gives %+v", got)
	}
}
