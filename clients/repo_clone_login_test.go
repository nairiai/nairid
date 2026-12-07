//go:build !windows

package clients

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"nairid/internal/testsupport"
)

// formerHomeLogin is the made-up login an older home clone holds in its address.
const formerHomeLogin = "ghs_p34FormerHomeLoginNeverShown"

// withLogin is the address https://<rest> with formerHomeLogin in it, as the hosted image saves the home repo's.
func withLogin(rest string) string { return "https://x-access-token:" + formerHomeLogin + "@" + rest }

func TestSameRepoWithALogin(t *testing.T) {
	for saved, want := range map[string]bool{
		withLogin("github.com/acme/web.git"):                                     true,
		withLogin("github.com/acme/web"):                                         true,
		withLogin("GitHub.com/Acme/WEB.git"):                                     true,
		"https://" + formerHomeLogin + "@github.com/acme/web.git":                true,
		"HTTPS://x-access-token:" + formerHomeLogin + "@github.com/acme/web.git": true,

		webAddress:                                                              false,
		"https://github.com/acme/web":                                           false,
		withLogin("github.com/acme/other.git"):                                  false,
		withLogin("github.com/other/web.git"):                                   false,
		withLogin("github.com/acme/web-old.git"):                                false,
		withLogin("github.com.evil.example/acme/web.git"):                       false,
		withLogin("evil.example/github.com/acme/web.git"):                       false,
		withLogin("github.com:8443/acme/web.git"):                               false,
		"http://x-access-token:" + formerHomeLogin + "@github.com/acme/web.git": false,
		"ssh://git@github.com/acme/web.git":                                     false,
		"git@github.com:acme/web.git":                                           false,
		withLogin("github.com/acme/web.git/"):                                   false,
		withLogin("github.com/acme/web.git.git"):                                false,
		withLogin("github.com/acme/web/extra.git"):                              false,
		withLogin("github.com//acme/web.git"):                                   false,
		withLogin("github.com/acme/%77eb.git"):                                  false,
		withLogin("github.com/acme/web.git?ref=main"):                           false,
		withLogin("github.com/acme/web.git?"):                                   false,
		withLogin("github.com/acme/web.git#main"):                               false,
		withLogin("github.com/acme/web.git\nhttps://x@y/"):                      false,
		"": false,
	} {
		if got := sameRepoWithALogin(saved, webAddress); got != want {
			t.Errorf("sameRepoWithALogin(%q) = %v, want %v", saved, got, want)
		}
	}
}

// cloneSavedWithALogin is a clone of acme/web at ownerDir/name whose origin is saved as saved, the way the hosted
// image saves its home repo's.
func cloneSavedWithALogin(t *testing.T, fake *testsupport.FakeAgentUser, ownerDir, name, saved string) string {
	t.Helper()
	clone := filepath.Join(ownerDir, name)
	if out, err := exec.Command(fake.GitPath(), "clone", "-q", webAddress, clone).CombinedOutput(); err != nil {
		t.Fatalf("git clone: %v\n%s", err, out)
	}
	fake.Git(t, clone, "remote", "set-url", "origin", saved)
	return clone
}

// A clone that was the agent's home repo before is taken as the clone nairid makes: the same address and the same
// way to the login, with the old login gone from its config and from every log line, command line and error.
func TestTakeCloneSavedWithALogin_MakesItTheCloneNairidMakes(t *testing.T) {
	ownerDir, fake := hostedCloneSetup(t)
	logs := testsupport.CaptureLog(t)
	if err := CloneRepoAsAgentUser(ownerDir, ".made+nairid-clone", "made", webAddress, testDiskFull); err != nil {
		t.Fatalf("CloneRepoAsAgentUser: %v", err)
	}
	clone := cloneSavedWithALogin(t, fake, ownerDir, "web", withLogin("github.com/acme/web.git"))

	taken, err := TakeCloneSavedWithALogin(clone, webAddress)

	if err != nil || !taken {
		t.Fatalf("TakeCloneSavedWithALogin = %v, %v; want it taken", taken, err)
	}
	if isClone, err := IsCloneOf(clone, webAddress); err != nil || !isClone {
		t.Errorf("IsCloneOf after the take = %v, %v; want true", isClone, err)
	}
	credentials := func(dir string) string {
		return fake.Git(t, dir, "config", "--local", "--get-regexp", "^credential")
	}
	if got, want := credentials(clone), credentials(filepath.Join(ownerDir, "made")); got != want {
		t.Errorf("the taken clone gets its login with\n%s\nwant as a clone nairid made:\n%s", got, want)
	}
	if out, err := exec.Command(fake.GitPath(), "-C", clone, "fetch", "-q", "origin").CombinedOutput(); err != nil {
		t.Errorf("a fetch in the taken clone failed: %v\n%s", err, out)
	}
	if files := testsupport.FilesHolding(t, ownerDir, formerHomeLogin); len(files) > 0 {
		t.Errorf("the old login is still saved in %v", files)
	}
	for where, text := range map[string]string{
		"the log": logs.String(), "a command line given to sudo": fake.SudoCalls(),
		"git's arguments": strings.Join(fake.GitArgs(), "\n"),
	} {
		if strings.Contains(text, formerHomeLogin) || strings.Contains(text, testLogin) {
			t.Errorf("a login is in %s:\n%s", where, text)
		}
	}
}

// Only the same repo is taken. Any other address, or more than one, leaves the clone as it is.
func TestTakeCloneSavedWithALogin_LeavesAnyOtherCloneAsItIs(t *testing.T) {
	for _, tc := range []struct {
		why   string
		saved []string
	}{
		{"another repo with a login", []string{withLogin("github.com/acme/other.git")}},
		{"another host with a login", []string{withLogin("github.com.evil.example/acme/web.git")}},
		{"the same repo with a login, and another address too", []string{
			withLogin("github.com/acme/web.git"), "https://github.com/acme/other.git",
		}},
	} {
		t.Run(tc.why, func(t *testing.T) {
			ownerDir, fake := hostedCloneSetup(t)
			logs := testsupport.CaptureLog(t)
			clone := cloneSavedWithALogin(t, fake, ownerDir, "web", tc.saved[0])
			for _, more := range tc.saved[1:] {
				fake.Git(t, clone, "config", "--add", "remote.origin.url", more)
			}
			config := readTestFile(t, filepath.Join(clone, ".git", "config"))

			taken, err := TakeCloneSavedWithALogin(clone, webAddress)

			if err != nil || taken {
				t.Errorf("TakeCloneSavedWithALogin = %v, %v; want it left", taken, err)
			}
			if got := readTestFile(t, filepath.Join(clone, ".git", "config")); got != config {
				t.Errorf("the config changed:\n%s\nwant\n%s", got, config)
			}
			if strings.Contains(logs.String(), formerHomeLogin) {
				t.Errorf("the login is in the log:\n%s", logs.String())
			}
		})
	}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}
