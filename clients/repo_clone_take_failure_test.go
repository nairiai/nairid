//go:build !windows

package clients

import (
	"path/filepath"
	"strings"
	"testing"

	"nairid/internal/testsupport"
)

// failGitConfigWrite puts a git first on PATH that fails the write of key, after writing it when landed, and
// runs the fake agent user's git for every other call. It records nothing.
func failGitConfigWrite(t *testing.T, fake *testsupport.FakeAgentUser, key string, landed bool) {
	t.Helper()
	fail := "exit 255"
	if landed {
		fail = "'" + fake.GitPath() + "' \"$@\"; exit 1"
	}
	testsupport.PutFirstOnPath(t, "git", "#!/bin/sh\ncase \"$*\" in *\"--replace-all "+key+" \"*) "+fail+" ;; esac\n"+
		"exec '"+fake.GitPath()+"' \"$@\"\n")
}

// A take that cannot save one of its settings leaves the clone as it was: the address with the login, and none of
// the login settings it saved before. The error says what failed, with no login in it.
func TestTakeCloneSavedWithALogin_ATakeThatFailsLeavesTheCloneAsItWas(t *testing.T) {
	for _, key := range []string{"credential.helper", "credential.https://github.com.helper", "remote.origin.url"} {
		t.Run("saving "+key+" fails", func(t *testing.T) {
			ownerDir, fake := hostedCloneSetup(t)
			logs := testsupport.CaptureLog(t)
			clone := cloneSavedWithALogin(t, fake, ownerDir, "web", withLogin("github.com/acme/web.git"))
			before := fake.Git(t, clone, "config", "--local", "--list")
			failGitConfigWrite(t, fake, key, false)

			taken, err := TakeCloneSavedWithALogin(clone, webAddress)

			if taken || err == nil || !strings.Contains(err.Error(), "failed to save "+key+" in the clone of "+webAddress) {
				t.Errorf("TakeCloneSavedWithALogin = %v, %v; want it refused with the failed setting named", taken, err)
			}
			if after := fake.Git(t, clone, "config", "--local", "--list"); after != before {
				t.Errorf("the clone's config is\n%s\nwant it as it was:\n%s", after, before)
			}
			for where, text := range map[string]string{
				"the error": err.Error(), "the log": logs.String(), "a command line given to sudo": fake.SudoCalls(),
				"git's arguments": strings.Join(fake.GitArgs(), "\n"),
			} {
				if strings.Contains(text, formerHomeLogin) {
					t.Errorf("the old login is in %s", where)
				}
			}
		})
	}
}

// A login setting the clone had a value of its own for is not put back, since the value would go on a command
// line. The error says so.
func TestTakeCloneSavedWithALogin_SaysWhichSettingOfItsOwnItCouldNotPutBack(t *testing.T) {
	ownerDir, fake := hostedCloneSetup(t)
	clone := cloneSavedWithALogin(t, fake, ownerDir, "web", withLogin("github.com/acme/web.git"))
	fake.Git(t, clone, "config", "credential.helper", "store")
	failGitConfigWrite(t, fake, "remote.origin.url", false)

	taken, err := TakeCloneSavedWithALogin(clone, webAddress)

	if taken || err == nil || !strings.Contains(err.Error(), "credential.helper had values of the clone's own, which may stay replaced") {
		t.Errorf("TakeCloneSavedWithALogin = %v, %v; want it refused, saying credential.helper may stay replaced", taken, err)
	}
	if config := fake.Git(t, clone, "config", "--local", "--list"); strings.Contains(config, "credential.https://github.com.helper=") {
		t.Errorf("nairid's login helper stayed in the clone:\n%s", config)
	}
	if strings.Contains(fake.SudoCalls(), "store") {
		t.Error("a value of the clone's own went on a command line")
	}
}

// A write of the origin that reports a failure but was saved leaves the clone taken, not without its login.
func TestTakeCloneSavedWithALogin_AnOriginSavedDespiteAFailureIsTaken(t *testing.T) {
	ownerDir, fake := hostedCloneSetup(t)
	clone := cloneSavedWithALogin(t, fake, ownerDir, "web", withLogin("github.com/acme/web.git"))
	failGitConfigWrite(t, fake, "remote.origin.url", true)

	taken, err := TakeCloneSavedWithALogin(clone, webAddress)

	if !taken || err != nil {
		t.Errorf("TakeCloneSavedWithALogin = %v, %v; want it taken", taken, err)
	}
	if got := fake.Git(t, clone, "config", "--local", "--get-all", "credential.https://github.com.helper"); got != gitHubLoginHelper {
		t.Errorf("the clone's login helper is %q, want nairid's", got)
	}
	if files := testsupport.FilesHolding(t, filepath.Join(clone, ".git"), formerHomeLogin); len(files) > 0 {
		t.Errorf("the old login is still saved in %v", files)
	}
}
