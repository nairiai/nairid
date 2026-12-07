//go:build !windows

package usecases

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"nairid/clients"
	"nairid/internal/testsupport"
	"nairid/utils"
)

// formerHomeTestLogin is the made-up login an older home clone holds in its address.
const formerHomeTestLogin = "ghs_p34FormerHomeUsecaseLoginNeverShown"

// An admin made acme/web, once the agent's only repo, its second repo. Its clone on the volume still holds the
// login the hosted image saved in its address. It is taken as the clone nairid makes, also after a restart, and
// new jobs start. The old login is in no log line, no command line and no file.
func TestExtraRepoClones_TakesTheCloneOfARepoThatWasTheHomeRepoBefore(t *testing.T) {
	f := newExtraClonesFixture(t, "acme/web")
	t.Cleanup(clients.SetAgentHomesDirForTest(agentHomesDir))
	t.Cleanup(utils.SetAgentHomesDirForTest(agentHomesDir))
	f.fake.Git(t, f.homeClone, "remote", "set-url", "origin", "https://github.com/acme/api.git")
	homeConfig := readFile(t, filepath.Join(f.homeClone, ".git", "config"))
	web := filepath.Join(f.ownerDir, "web")
	if out, err := exec.Command(f.fake.GitPath(), "clone", "-q", "https://github.com/acme/web.git", web).CombinedOutput(); err != nil {
		t.Fatalf("git clone: %v\n%s", err, out)
	}
	f.fake.Git(t, web, "remote", "set-url", "origin", "https://x-access-token:"+formerHomeTestLogin+"@github.com/acme/web.git")
	callsBefore := len(f.fake.GitArgs())
	clones := f.clones(t, "acme/web")

	clones.MakeMissing()
	clones.MakeMissing()

	if got := clones.State(); got != ClonesReady {
		t.Fatalf("the state is %v, want ready:\n%s", got, f.logs.String())
	}
	if got := f.fake.Git(t, web, "config", "--get-all", "remote.origin.url"); got != "https://github.com/acme/web.git" {
		t.Errorf("the clone's address is %q, want the plain one", got)
	}
	for _, args := range f.fake.GitArgs()[callsBefore:] {
		if strings.Contains(args, " clone ") {
			t.Errorf("git cloned with %q, want the clone that is there taken", args)
		}
	}
	if got := f.logLines("📦 " + web + " had a login in its address"); got != 1 {
		t.Errorf("the take was logged %d times, want once:\n%s", got, f.logs.String())
	}
	if got := readFile(t, filepath.Join(f.homeClone, ".git", "config")); got != homeConfig {
		t.Errorf("the home clone's config changed:\n%s\nwant\n%s", got, homeConfig)
	}

	restarted := f.clones(t, "acme/web")
	restarted.MakeMissing()
	if got := restarted.State(); got != ClonesReady {
		t.Errorf("after a restart the state is %v, want ready", got)
	}
	_, repos, done, err := guardedUseCase(t, f.homeClone).NewAgentJobFolders(restarted.AgentRepos(f.homeClone), restarted.State).
		MakeJobFolder("job_1")
	if err != nil {
		t.Fatalf("a new job got no folder: %v", err)
	}
	done()
	if len(repos) != 2 || repos[1].ClonePath != web {
		t.Errorf("the job's repos are %+v, want acme/web's folder from %s", repos, web)
	}

	for where, text := range map[string]string{
		"the log": f.logs.String(), "a command line given to sudo": f.fake.SudoCalls(),
		"git's arguments": strings.Join(f.fake.GitArgs(), "\n"),
	} {
		if strings.Contains(text, formerHomeTestLogin) {
			t.Errorf("the old login is in %s:\n%s", where, text)
		}
	}
	if files := testsupport.FilesHolding(t, agentHomesDir, formerHomeTestLogin); len(files) > 0 {
		t.Errorf("the old login is still saved in %v", files)
	}
}
