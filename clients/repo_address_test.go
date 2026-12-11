package clients

import (
	"strings"
	"testing"
)

// useGitLabHost sets NAIRI_GITLAB_HOST's host for one test.
func useGitLabHost(t *testing.T, host string) {
	t.Helper()
	if err := SetGitLabHost(host); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SetGitLabHost("") })
}

func TestReadRepoAddressReadsWebAndSSHAddressesAtAnyDepth(t *testing.T) {
	gitLab := func(path string) RepoAddress {
		return RepoAddress{Kind: RepoKindGitLab, Host: "gitlab.com", Path: path}
	}
	for address, want := range map[string]RepoAddress{
		"https://gitlab.com/group/sub/project":                       gitLab("group/sub/project"),
		"https://gitlab.com/group/sub/project.git":                   gitLab("group/sub/project"),
		"https://gitlab.com/Group/Sub/Project":                       gitLab("Group/Sub/Project"),
		"https://GitLab.COM/group/sub/project":                       gitLab("group/sub/project"),
		"https://gitlab.com/group/sub/project/":                      gitLab("group/sub/project"),
		"https://gitlab.com/group/sub/project.git/":                  gitLab("group/sub/project"),
		"https://oauth2:FAKE_TOKEN@gitlab.com/group/sub/project.git": gitLab("group/sub/project"),
		"https://FAKE_TOKEN@gitlab.com/group/project":                gitLab("group/project"),
		"https://user:p@ss@gitlab.com/group/project":                 gitLab("group/project"),
		"https://gitlab.com:443/group/project.git":                   gitLab("group/project"),
		"http://gitlab.com/group/project.git":                        gitLab("group/project"),
		"git@gitlab.com:group/sub/project.git":                       gitLab("group/sub/project"),
		"git@gitlab.com:group/sub/project":                           gitLab("group/sub/project"),
		"git@GitLab.com:a/b/c/d/e/project.git":                       gitLab("a/b/c/d/e/project"),
		"ssh://git@gitlab.com/group/sub/project.git":                 gitLab("group/sub/project"),
		"ssh://git@gitlab.com:2222/group/sub/project":                gitLab("group/sub/project"),
		"ssh://gitlab.com/group/project.git":                         gitLab("group/project"),
		"https://gitlab.com/mirrors/github.com/acme/api.git":         gitLab("mirrors/github.com/acme/api"),
		"https://gitlab.com/my_group/my-project.v2":                  gitLab("my_group/my-project.v2"),
		"https://github.com/acme/api.git":                            {Kind: RepoKindOther, Host: "github.com", Path: "acme/api"},
		"https://x-access-token:FAKE_TOKEN@github.com/Acme/API":      {Kind: RepoKindOther, Host: "github.com", Path: "Acme/API"},
		"git@github.com:acme/api.git":                                {Kind: RepoKindOther, Host: "github.com", Path: "acme/api"},
		"ssh://git@github.com/acme/api.git":                          {Kind: RepoKindOther, Host: "github.com", Path: "acme/api"},
		"https://github.acme.com/acme/api.git":                       {Kind: RepoKindOther, Host: "github.acme.com", Path: "acme/api"},
		"https://github.example.com:8443/acme/api.git":               {Kind: RepoKindOther, Host: "github.example.com:8443", Path: "acme/api"},
		"https://gitlab.com:8443/group/project.git":                  {Kind: RepoKindOther, Host: "gitlab.com:8443", Path: "group/project"},
		"https://gitlab.com.evil.com/group/project.git":              {Kind: RepoKindOther, Host: "gitlab.com.evil.com", Path: "group/project"},
		"git@gitlab.com.evil.com:group/project.git":                  {Kind: RepoKindOther, Host: "gitlab.com.evil.com", Path: "group/project"},
		"https://evil.com/gitlab.com/project.git":                    {Kind: RepoKindOther, Host: "evil.com", Path: "gitlab.com/project"},
		"https://about.gitlab.com/group/project.git":                 {Kind: RepoKindOther, Host: "about.gitlab.com", Path: "group/project"},
		"https://gitlab.example.com/group/project.git":               {Kind: RepoKindOther, Host: "gitlab.example.com", Path: "group/project"},
	} {
		got, ok := ReadRepoAddress(address)
		if !ok || got != want {
			t.Errorf("ReadRepoAddress(%q) = %+v, %v, want %+v", address, got, ok, want)
		}
	}
}

func TestReadRepoAddressRefusesAnAddressItCannotReadForSure(t *testing.T) {
	deepest := "https://gitlab.com/" + strings.Repeat("g/", 20) + "project"
	if got, ok := ReadRepoAddress(deepest); !ok || got.Kind != RepoKindGitLab {
		t.Fatalf("a project 20 groups deep is refused: %+v", got)
	}
	longest := "https://gitlab.com/group/" + strings.Repeat("p", 200-len("gitlab.com/group/"))
	if _, ok := ReadRepoAddress(longest); !ok {
		t.Fatalf("an address of 200 characters is refused")
	}
	for _, address := range []string{
		"",
		"https://gitlab.com/" + strings.Repeat("g/", 21) + "project",
		longest + "p",
		"https://gitlab.com/project",
		"https://gitlab.com/project.git",
		"https://gitlab.com/",
		"https://gitlab.com",
		"https://gitlab.com/group/./project",
		"https://gitlab.com/group/../project",
		"https://gitlab.com/../project",
		"https://gitlab.com/.../project",
		"https://gitlab.com/group/-project",
		"https://gitlab.com/-/project",
		"https://gitlab.com/group/-",
		"https://gitlab.com/my group/project",
		"https://gitlab.com/group/project name",
		"https://gitlab.com/group/*",
		"https://gitlab.com/group/proj*ect",
		"https://gitlab.com/group/project\n",
		"https://gitlab.com/group/project\nhttps://github.com/acme/api",
		"https://gitlab.com/group/project\r",
		"https://gitlab.com/group/project\t",
		"https://gitlab.com/group\\project",
		"https://gitlab.com/group//project",
		"https://gitlab.com//group/project",
		"https://gitlab.com/group/project//",
		"https://gitlab.com/group/project.git.git",
		"https://gitlab.com/group/project.GIT",
		"https://gitlab.com/group/pröject",
		"https://gitlab.com/group/project?ref=main",
		"https://gitlab.com/group/project#readme",
		"https://gitlab.com/group/%2e%2e/project",
		"https://gitlab.com:/group/project",
		"https://gitlab.com:0/group/project",
		"https://gitlab.com:65536/group/project",
		"https://gitlab.com:443x/group/project",
		"https://gitlab.com./group/project",
		"https://-gitlab.com/group/project",
		"https://gitlab_com/group/project",
		"https://[::1]/group/project",
		"https://-oProxyCommand=x@gitlab.com/group/project",
		"ssh://-oProxyCommand=x@gitlab.com/group/project",
		"git@gitlab.com:/group/project.git",
		"-oProxyCommand=x@gitlab.com:group/project.git",
		"gitlab.com:group/project.git",
		"@gitlab.com:group/project.git",
		"git@gitlab.com/x:group/project.git",
		"/srv/git/group/project.git",
		"../group/project",
		"file:///srv/git/group/project.git",
		"git://gitlab.com/group/project.git",
		"git+ssh://git@gitlab.com/group/project.git",
		"ftp://gitlab.com/group/project.git",
	} {
		if got, ok := ReadRepoAddress(address); ok || got != (RepoAddress{}) {
			t.Errorf("ReadRepoAddress(%q) = %+v, %v, want it refused", address, got, ok)
		}
	}
}

// git ends the host at a '?' or a '#', so https://evil.com?@gitlab.com/group/project goes to evil.com.
func TestAnAddressWithAQuestionMarkOrAHashIsNotRead(t *testing.T) {
	for _, address := range []string{
		"https://evil.com?@gitlab.com/group/project",
		"https://evil.com#@gitlab.com/group/project",
		"http://evil.com?@gitlab.com/group/project",
		"http://evil.com#@gitlab.com/group/project",
		"https://gitlab.com?@evil.com/group/project",
		"https://gitlab.com#@evil.com/group/project",
		"https://user:p?ss@gitlab.com/group/project",
		"https://user:p#ss@gitlab.com/group/project",
		"ssh://evil.com?@gitlab.com/group/project",
		"evil.com#@gitlab.com:group/project",
	} {
		if got, ok := ReadRepoAddress(address); ok || got != (RepoAddress{}) || got.Kind != RepoKindOther {
			t.Errorf("ReadRepoAddress(%q) = %+v, %v, want it refused", address, got, ok)
		}
	}
}

// git reads a host between brackets after an '@', and decodes an ssh:// address before it finds the host, so
// x@[evil.com]@gitlab.com:group/proj and ssh://git@evil.com%2F@gitlab.com/group/proj go to evil.com. A '%' in the
// login of a web address goes to the host the reader reads, so that address is still read.
func TestAnAddressWithABracketOrAnSSHAddressWithAPercentIsNotRead(t *testing.T) {
	for _, address := range []string{
		"x@[evil.com]@gitlab.com:group/proj",
		"ssh://x@[evil.com]@gitlab.com/group/proj",
		"ssh://git@[evil.com]@gitlab.com:22/group/proj",
		"ssh://git@evil.com%2F@gitlab.com/group/proj",
		"ssh://x%40%5Bevil.com%5D%40@gitlab.com/group/proj",
		"x@[gitlab.com]@evil.com:group/proj",
		"ssh://x@[gitlab.com]@evil.com/group/proj",
		"ssh://git@[gitlab.com]@evil.com:22/group/proj",
		"ssh://git@gitlab.com%2F@evil.com/group/proj",
		"ssh://x%40%5Bgitlab.com%5D%40@evil.com/group/proj",
		"git@evil.com%2F@gitlab.com:group/proj",
		"https://x@[evil.com]@gitlab.com/group/proj",
		"https://gitlab.com/group/[proj]",
		"git@gitlab.com:group/[proj]",
		"ssh://git@gitlab.com/[group]/proj",
	} {
		if got, ok := ReadRepoAddress(address); ok || got != (RepoAddress{}) || got.Kind != RepoKindOther {
			t.Errorf("ReadRepoAddress(%q) = %+v, %v, want it refused", address, got, ok)
		}
	}
	want := RepoAddress{Kind: RepoKindGitLab, Host: "gitlab.com", Path: "group/proj"}
	if got, ok := ReadRepoAddress("https://user:p%40ss@gitlab.com/group/proj"); !ok || got != want {
		t.Errorf("a web address with a '%%' in its login is read as %+v, %v, want %+v", got, ok, want)
	}
}

func TestNAIRI_GITLAB_HOSTNamesOneMoreGitLabHostExactly(t *testing.T) {
	useGitLabHost(t, "GitLab.Example.com")
	for address, want := range map[string]RepoAddress{
		"https://gitlab.example.com/group/sub/project.git":    {Kind: RepoKindGitLab, Host: "gitlab.example.com", Path: "group/sub/project"},
		"git@gitlab.example.com:group/project.git":            {Kind: RepoKindGitLab, Host: "gitlab.example.com", Path: "group/project"},
		"ssh://git@GITLAB.example.com:2222/group/project.git": {Kind: RepoKindGitLab, Host: "gitlab.example.com", Path: "group/project"},
		"https://gitlab.com/group/project.git":                {Kind: RepoKindGitLab, Host: "gitlab.com", Path: "group/project"},
		"https://gitlab.example.com:8443/group/project.git":   {Kind: RepoKindOther, Host: "gitlab.example.com:8443", Path: "group/project"},
		"https://gitlab.example.com.evil.com/group/project":   {Kind: RepoKindOther, Host: "gitlab.example.com.evil.com", Path: "group/project"},
		"https://evil-gitlab.example.com/group/project":       {Kind: RepoKindOther, Host: "evil-gitlab.example.com", Path: "group/project"},
		"https://sub.gitlab.example.com/group/project":        {Kind: RepoKindOther, Host: "sub.gitlab.example.com", Path: "group/project"},
		"https://example.com/gitlab.example.com/project.git":  {Kind: RepoKindOther, Host: "example.com", Path: "gitlab.example.com/project"},
		"https://github.com/acme/api.git":                     {Kind: RepoKindOther, Host: "github.com", Path: "acme/api"},
	} {
		got, ok := ReadRepoAddress(address)
		if !ok || got != want {
			t.Errorf("ReadRepoAddress(%q) = %+v, %v, want %+v", address, got, ok, want)
		}
	}
	if err := SetGitLabHost(""); err != nil {
		t.Fatal(err)
	}
	if got, _ := ReadRepoAddress("https://gitlab.example.com/group/project.git"); got.Kind != RepoKindOther {
		t.Errorf("without NAIRI_GITLAB_HOST, gitlab.example.com is %s", got.Kind)
	}
}

func TestNAIRI_GITLAB_HOSTRefusesAllButOneBareHostName(t *testing.T) {
	t.Cleanup(func() { _ = SetGitLabHost("") })
	for value, why := range map[string]string{
		"https://gitlab.example.com":           "it has a scheme, such as https://",
		"ssh://gitlab.example.com":             "it has a scheme, such as https://",
		"gitlab.example.com/group":             "it has a path",
		"gitlab.example.com/":                  "it has a path",
		"gitlab.example.com:8443":              "it has a port",
		"gitlab.example.com gitlab.other.com":  "it names more than one host, or holds a space",
		"gitlab.example.com,gitlab.other.com":  "it names more than one host, or holds a space",
		"gitlab.example.com;gitlab.other.com":  "it names more than one host, or holds a space",
		" gitlab.example.com":                  "it names more than one host, or holds a space",
		"gitlab.example.com\n":                 "it names more than one host, or holds a space",
		"oauth2:FAKE_TOKEN@gitlab.example.com": "it holds a login",
		"gitlab.example.com.":                  "it is not a host name",
		"-gitlab.example.com":                  "it is not a host name",
		"gitlab_example.com":                   "it is not a host name",
		"*.example.com":                        "it is not a host name",
		"github.com":                           "github.com is not a GitLab server",
		"GitHub.com":                           "github.com is not a GitLab server",
	} {
		err := SetGitLabHost(value)
		want := "NAIRI_GITLAB_HOST is refused: " + why + ". Give one bare host name, as in gitlab.example.com"
		if err == nil || err.Error() != want {
			t.Errorf("SetGitLabHost(%q) = %v, want %q", value, err, want)
		}
		if err != nil && strings.Contains(value, "FAKE_TOKEN") && strings.Contains(err.Error(), "FAKE_TOKEN") {
			t.Errorf("the error repeats the value: %v", err)
		}
	}
	if got, _ := ReadRepoAddress("https://gitlab.example.com/group/project.git"); got.Kind != RepoKindOther {
		t.Errorf("a refused value made gitlab.example.com %s", got.Kind)
	}
	for _, value := range []string{"", "gitlab.example.com", "GitLab.Example.COM", "gitlab", "10.0.0.5", "git-lab.example.com"} {
		if err := SetGitLabHost(value); err != nil {
			t.Errorf("SetGitLabHost(%q) = %v, want it taken", value, err)
		}
	}
}

func TestOriginAddressReadsTheOriginOnce(t *testing.T) {
	withoutMachineGitConfig(t)
	repo := t.TempDir()
	mustGit(t, repo, "init", "-q")
	git := NewGitClient()
	git.SetRepoPathProvider(func() string { return repo })
	if got, err := git.OriginAddress(); err == nil || got != (RepoAddress{}) {
		t.Errorf("a repo without origin gives %+v, %v", got, err)
	}
	mustGit(t, repo, "remote", "add", "origin", "git@gitlab.com:group/sub/project.git")
	if got, err := git.OriginAddress(); err != nil || got != (RepoAddress{Kind: RepoKindGitLab, Host: "gitlab.com", Path: "group/sub/project"}) {
		t.Errorf("OriginAddress() = %+v, %v", got, err)
	}
	mustGit(t, repo, "remote", "set-url", "origin", "https://gitlab.com/group/../project.git")
	if got, err := git.OriginAddress(); err == nil || got != (RepoAddress{}) {
		t.Errorf("an origin the reader refuses gives %+v, %v", got, err)
	}
}

func TestTheRepositoryIdentifierOfAnSSHAddressOnGitLab(t *testing.T) {
	withoutMachineGitConfig(t)
	useGitLabHost(t, "gitlab.example.com")
	for address, want := range map[string]string{
		"git@gitlab.com:group/sub/project.git":                "gitlab.com/group/sub/project",
		"git@gitlab.com:Group/Sub/Project":                    "gitlab.com/Group/Sub/Project",
		"ssh://git@gitlab.com/group/sub/project.git":          "gitlab.com/group/sub/project",
		"ssh://git@gitlab.com:22/group/project.git":           "gitlab.com/group/project",
		"ssh://oauth2:FAKE_TOKEN@gitlab.com/group/project":    "gitlab.com/group/project",
		"http://gitlab.com/group/project.git":                 "gitlab.com/group/project",
		"git@gitlab.example.com:group/sub/project.git":        "gitlab.example.com/group/sub/project",
		"ssh://git@gitlab.example.com:2222/group/project.git": "gitlab.example.com/group/project",
	} {
		repo := t.TempDir()
		mustGit(t, repo, "init", "-q")
		mustGit(t, repo, "remote", "add", "origin", address)
		git := NewGitClient()
		git.SetRepoPathProvider(func() string { return repo })
		if got, err := git.GetRepositoryIdentifier(); err != nil || got != want {
			t.Errorf("%s: identifier %q, %v, want %q", address, got, err, want)
		}
	}
	for _, address := range []string{
		"ssh://git@github.com/acme/api.git",
		"git@github.acme.com:acme/api.git",
		"http://github.com/acme/api.git",
		"git@gitlab.com.evil.com:group/project.git",
		"git@gitlab.com:group/../project.git",
		"git@gitlab.com:project.git",
		"ssh://git@gitlab.com/group/proj*ect.git",
	} {
		repo := t.TempDir()
		mustGit(t, repo, "init", "-q")
		mustGit(t, repo, "remote", "add", "origin", address)
		git := NewGitClient()
		git.SetRepoPathProvider(func() string { return repo })
		if got, err := git.GetRepositoryIdentifier(); err == nil || !strings.Contains(err.Error(), "unsupported remote URL format") {
			t.Errorf("%s: identifier %q, %v, want it unsupported, as before", address, got, err)
		}
	}
}
