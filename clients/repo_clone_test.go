//go:build !windows

package clients

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"nairid/internal/testsupport"
)

const (
	testLogin    = "ghs_p31TestLoginNeverShown"
	webAddress   = "https://github.com/acme/web.git"
	webTempName  = ".web+nairid-clone"
	otherAddress = "https://github.com/acme/other.git"
	testDiskFull = 95
)

// hostedCloneSetup is a hosted agent's owner folder, with a fake agent user and acme/web on the fake GitHub.
func hostedCloneSetup(t *testing.T, gitConfig ...string) (ownerDir string, fake *testsupport.FakeAgentUser) {
	t.Helper()
	t.Setenv("AGENT_EXEC_USER", "agentrunner")
	t.Setenv("AGENT_HTTP_PROXY", "")
	t.Setenv("GH_TOKEN", testLogin)
	stubGitIdentity(t, "nairi-ai", "agent@nairi.ai")
	fake = testsupport.InstallFakeAgentUser(t, gitConfig...)
	fake.MakeRemote(t, "acme/web")
	ownerDir = filepath.Join(resolvedTempDir(t), "repos", "acme")
	if err := os.MkdirAll(ownerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return ownerDir, fake
}

func TestCloneRepoAsAgentUser_TheLoginReachesGitOnlyThroughItsEnv(t *testing.T) {
	ownerDir, fake := hostedCloneSetup(t)
	logs := testsupport.CaptureLog(t)

	if err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress, testDiskFull); err != nil {
		t.Fatalf("CloneRepoAsAgentUser: %v", err)
	}

	clone := filepath.Join(ownerDir, "web")
	if got := fake.Git(t, clone, "config", "--get", "remote.origin.url"); got != webAddress {
		t.Errorf("the clone's saved address is %q, want %q", got, webAddress)
	}
	if strings.Contains(fake.SudoCalls(), testLogin) {
		t.Error("the login is in sudo's command line, which every process list shows")
	}
	if !strings.Contains(fake.SudoCalls(), "clone --quiet") {
		t.Error("the clone did not run through sudo")
	}
	for _, args := range fake.GitArgs() {
		if strings.Contains(args, testLogin) {
			t.Errorf("the login is in git's command line: %q", args)
		}
	}
	if strings.Contains(logs.String(), testLogin) {
		t.Error("the login is in the log")
	}
	if files := testsupport.FilesHolding(t, ownerDir, testLogin); len(files) > 0 {
		t.Errorf("the login is saved in %v", files)
	}
	cloneCalls := 0
	for i, args := range fake.GitArgs() {
		if strings.Contains(args, " clone ") {
			cloneCalls++
			if env := fake.GitEnv()[i]; env != "HOME=/home/agentrunner GH_TOKEN="+testLogin {
				t.Errorf("the clone ran with %q, want the agent user's home and the login in its env", env)
			}
		}
	}
	if cloneCalls != 1 {
		t.Errorf("git clone ran %d times, want once", cloneCalls)
	}
}

// In a sandbox whose proxy fills in the login, git must reach GitHub through that proxy and trust its
// certificate, so the clone keeps those settings of nairid's env, and nothing else of it. They come over stdin,
// since a proxy's password in sudo's command line is in every process list.
func TestCloneRepoAsAgentUser_KeepsTheProxyAndCertificateOfNairidsEnv(t *testing.T) {
	ownerDir, fake := hostedCloneSetup(t)
	const proxy = "http://agent:proxy-secret-7Q@proxy.test:3128"
	t.Setenv("HTTPS_PROXY", proxy)
	t.Setenv("no_proxy", "localhost")
	t.Setenv("GIT_SSL_CAINFO", "/etc/proxy-test/ca.crt")
	t.Setenv("SSL_CERT_FILE", "/etc/proxy-test/ca.crt")
	t.Setenv("NAIRI_TEST_SETTING", "nairid-only")
	cloneEnv := recordCloneEnv(t, fake)

	if err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress, testDiskFull); err != nil {
		t.Fatalf("CloneRepoAsAgentUser: %v", err)
	}

	data := cloneEnv()
	env := strings.Split(data, "\n")
	for _, want := range []string{
		"HTTPS_PROXY=" + proxy, "no_proxy=localhost",
		"GIT_SSL_CAINFO=/etc/proxy-test/ca.crt", "SSL_CERT_FILE=/etc/proxy-test/ca.crt",
	} {
		if !slices.Contains(env, want) {
			t.Errorf("the clone ran without %s:\n%s", want, data)
		}
	}
	if strings.Contains(data, "NAIRI_TEST_SETTING") {
		t.Errorf("the clone got more of nairid's env than its proxy and certificate:\n%s", data)
	}
	if calls := fake.SudoCalls(); strings.Contains(calls, "proxy-secret-7Q") || strings.Contains(calls, "HTTPS_PROXY") {
		t.Errorf("the proxy is in sudo's command line, which every process list shows:\n%s", calls)
	}
}

// recordCloneEnv puts a git ahead of the fake's on PATH that saves the clone's env, and gives what was saved.
func recordCloneEnv(t *testing.T, fake *testsupport.FakeAgentUser) func() string {
	t.Helper()
	saved := filepath.Join(t.TempDir(), "clone-env")
	bin := t.TempDir()
	testsupport.WriteScript(t, filepath.Join(bin, "git"), "#!/bin/sh\ncase \" $* \" in *\" clone \"*) env > "+
		strconv.Quote(saved)+";; esac\nexec "+strconv.Quote(fake.GitPath())+" \"$@\"\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() string {
		data, err := os.ReadFile(saved)
		if err != nil {
			t.Fatalf("no clone ran: %v\n%s", err, fake.SudoCalls())
		}
		return string(data)
	}
}

// A login read from a file often ends in a line break. The clone's stdin is one login line and then the proxy's,
// so that break must not leave the proxy settings behind an empty line.
func TestCloneRepoAsAgentUser_DropsALineEndAfterTheLogin(t *testing.T) {
	ownerDir, fake := hostedCloneSetup(t)
	t.Setenv("GH_TOKEN", testLogin+"\r\n")
	t.Setenv("HTTPS_PROXY", "http://proxy.test:3128")
	cloneEnv := recordCloneEnv(t, fake)

	if err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress, testDiskFull); err != nil {
		t.Fatalf("CloneRepoAsAgentUser: %v", err)
	}

	if env := strings.Split(cloneEnv(), "\n"); !slices.Contains(env, "HTTPS_PROXY=http://proxy.test:3128") {
		t.Errorf("the clone ran without the proxy:\n%s", strings.Join(env, "\n"))
	}
	for i, args := range fake.GitArgs() {
		if env := fake.GitEnv()[i]; strings.Contains(args, " clone ") && env != "HOME=/home/agentrunner GH_TOKEN="+testLogin {
			t.Errorf("the clone ran with %q, want the login without its line end", env)
		}
	}
}

// A login with a line break inside would put its second line where the clone reads proxy settings, and the clone
// exports those, so an env the allowlist leaves out could reach git.
func TestCloneRepoAsAgentUser_RefusesALoginThatSpansLines(t *testing.T) {
	for name, login := range map[string]string{
		"a setting after it":  testLogin + "\nNAIRI_TEST_SETTING=injected",
		"a carriage return":   testLogin + "\rNAIRI_TEST_SETTING=injected",
		"an empty line in it": testLogin + "\n\nNAIRI_TEST_SETTING=injected",
	} {
		t.Run(name, func(t *testing.T) {
			ownerDir, fake := hostedCloneSetup(t)
			t.Setenv("GH_TOKEN", login)

			err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress, testDiskFull)
			if err == nil {
				t.Fatal("a login that spans lines was used")
			}
			if strings.Contains(err.Error(), testLogin) || strings.Contains(err.Error(), "injected") {
				t.Errorf("the error holds the login: %v", err)
			}
			if calls := fake.SudoCalls(); calls != "" {
				t.Errorf("sudo ran for a refused login:\n%s", calls)
			}
			if _, err := os.Lstat(filepath.Join(ownerDir, "web")); !os.IsNotExist(err) {
				t.Errorf("a clone is at web: %v", err)
			}
		})
	}
}

// Every git command later run in the clone, by nairid or by the coding tool, gets the login from its own env,
// for github.com only, and before any helper of the agent user's own config.
func TestCloneRepoAsAgentUser_TheCloneAsksItsEnvForTheLoginToGitHubOnly(t *testing.T) {
	ownerDir, _ := hostedCloneSetup(t)
	if err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress, testDiskFull); err != nil {
		t.Fatalf("CloneRepoAsAgentUser: %v", err)
	}
	userConfig := filepath.Join(resolvedTempDir(t), "gitconfig")
	helper := "[credential]\n\thelper = \"!printf 'username=someone\\\\npassword=from-user-config\\\\n'; :\"\n"
	if err := os.WriteFile(userConfig, []byte(helper), 0o644); err != nil {
		t.Fatal(err)
	}
	fill := func(host string) string {
		cmd := exec.Command("git", "credential", "fill")
		cmd.Dir = filepath.Join(ownerDir, "web")
		cmd.Env = append(os.Environ(), "GH_TOKEN=later-login", "GIT_CONFIG_GLOBAL="+userConfig, "GIT_TERMINAL_PROMPT=0")
		cmd.Stdin = strings.NewReader("protocol=https\nhost=" + host + "\n\n")
		out, _ := cmd.Output()
		return string(out)
	}

	if got := fill("github.com"); !strings.Contains(got, "username=x-access-token\npassword=later-login\n") {
		t.Errorf("git in the clone got %q from the credential helpers, want the login from its env", got)
	}
	if got := fill("evil.example"); got != "" {
		t.Errorf("git in the clone gives %q to another host, want nothing", got)
	}
}

func TestCloneRepoAsAgentUser_AFailureHoldsNoLoginAndLeavesNothing(t *testing.T) {
	ownerDir, _ := hostedCloneSetup(t)

	gone := "https://github.com/acme/gone.git"
	err := CloneRepoAsAgentUser(ownerDir, ".gone+nairid-clone", "gone", gone, testDiskFull)

	if err == nil {
		t.Fatal("cloning a repo that is not there succeeded")
	}
	if strings.Contains(err.Error(), testLogin) {
		t.Errorf("the error holds the login: %v", err)
	}
	if entries, _ := os.ReadDir(ownerDir); len(entries) != 0 {
		t.Errorf("a failed clone left %v", entries)
	}
}

func TestCloneRepoAsAgentUser_RunsNoHook(t *testing.T) {
	template := resolvedTempDir(t)
	ran := filepath.Join(resolvedTempDir(t), "hook-ran")
	hook := "#!/bin/sh\ntouch " + ran + "\n"
	if err := os.MkdirAll(filepath.Join(template, "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(template, "hooks", "post-checkout"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	ownerDir, _ := hostedCloneSetup(t, "init.templateDir="+template)

	if err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress, testDiskFull); err != nil {
		t.Fatalf("CloneRepoAsAgentUser: %v", err)
	}

	if exists(ran) {
		t.Error("a hook ran during the clone")
	}
}

func TestCloneRepoAsAgentUser_MakesAHalfMadeCloneAgain(t *testing.T) {
	ownerDir, _ := hostedCloneSetup(t)
	writeTestFile(t, filepath.Join(ownerDir, webTempName, ".git", "half"))

	if err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress, testDiskFull); err != nil {
		t.Fatalf("CloneRepoAsAgentUser: %v", err)
	}

	if exists(filepath.Join(ownerDir, webTempName)) || exists(filepath.Join(ownerDir, "web", ".git", "half")) {
		t.Error("the half-made clone is still there")
	}
	if !exists(filepath.Join(ownerDir, "web", ".git", "HEAD")) {
		t.Error("the clone was not made again")
	}
}

func TestCloneRepoAsAgentUser_RemovesALinkPlantedAtItsTemporaryNameNotWhatItPointsTo(t *testing.T) {
	ownerDir, _ := hostedCloneSetup(t)
	kept := filepath.Join(resolvedTempDir(t), "keep.txt")
	writeTestFile(t, kept)
	if err := os.Symlink(filepath.Dir(kept), filepath.Join(ownerDir, webTempName)); err != nil {
		t.Fatal(err)
	}

	if err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress, testDiskFull); err != nil {
		t.Fatalf("CloneRepoAsAgentUser: %v", err)
	}

	if entries, _ := os.ReadDir(filepath.Dir(kept)); len(entries) != 1 || !exists(kept) {
		t.Errorf("the folder behind the link holds %v, want only its own file", entries)
	}
	if !exists(filepath.Join(ownerDir, "web", ".git", "HEAD")) {
		t.Error("the clone was not made")
	}
}

// The clone takes its folder only while nothing is there, also when something comes there during the clone.
func TestCloneRepoAsAgentUser_NeverReplacesWhatIsThere(t *testing.T) {
	for _, put := range []string{"folder", "file", "link", "dangling link"} {
		t.Run(put, func(t *testing.T) {
			ownerDir, _ := hostedCloneSetup(t)
			target := filepath.Join(ownerDir, "web")
			kept := filepath.Join(resolvedTempDir(t), "keep.txt")
			writeTestFile(t, kept)
			nowhere := filepath.Join(filepath.Dir(kept), "nowhere")
			switch put {
			case "dangling link":
				if err := os.Symlink(nowhere, target); err != nil {
					t.Fatal(err)
				}
			case "folder":
				writeTestFile(t, filepath.Join(target, "work.txt"))
			case "file":
				writeTestFile(t, target)
			case "link":
				if err := os.Symlink(filepath.Dir(kept), target); err != nil {
					t.Fatal(err)
				}
			}

			if err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress, testDiskFull); err == nil {
				t.Fatal("the clone succeeded with something in its folder")
			}

			if put == "folder" {
				if entries, _ := os.ReadDir(target); len(entries) != 1 {
					t.Errorf("the folder holds %v, want only its own file", entries)
				}
			}
			if put == "dangling link" {
				if got, err := os.Readlink(target); err != nil || got != nowhere {
					t.Errorf("the link points to %q (%v), want %q", got, err, nowhere)
				}
			}
			if entries, _ := os.ReadDir(filepath.Dir(kept)); len(entries) != 1 || !exists(kept) {
				t.Errorf("the folder behind the link holds %v, want only its own file", entries)
			}
			if exists(filepath.Join(ownerDir, webTempName)) {
				t.Error("the clone was left under its temporary name")
			}
		})
	}
}

func TestCloneRepoAsAgentUser_RefusesAFolderReachedThroughALink(t *testing.T) {
	ownerDir, _ := hostedCloneSetup(t)
	link := filepath.Join(resolvedTempDir(t), "acme")
	if err := os.Symlink(ownerDir, link); err != nil {
		t.Fatal(err)
	}

	if err := CloneRepoAsAgentUser(link, webTempName, "web", webAddress, testDiskFull); err == nil {
		t.Error("the clone through a link succeeded")
	}
	if exists(filepath.Join(ownerDir, "web")) {
		t.Error("a clone was made behind the link")
	}
}

// hangingGit puts a git first on PATH whose clone starts a child, makes its folder, runs more and waits for
// the child. It gives the files with the pids of the clone and of its child.
func hangingGit(t *testing.T, more string) (gitPID, childPID string) {
	t.Helper()
	dir := resolvedTempDir(t)
	gitPID, childPID = filepath.Join(dir, "git.pid"), filepath.Join(dir, "child.pid")
	testsupport.PutFirstOnPath(t, "git", "#!/bin/sh\necho $$ > "+gitPID+"\nsleep 120 &\necho $! > "+childPID+"\n"+
		"for arg; do last=$arg; done\nmkdir -p \"$last\"\n"+more+"\nwait\n")
	return gitPID, childPID
}

func setCloneLimits(t *testing.T, timeout, grace time.Duration) {
	t.Helper()
	originalTimeout, originalGrace, originalDelay := RepoCloneTimeout, RepoCloneGrace, FetchOriginWaitDelay
	RepoCloneTimeout, RepoCloneGrace, FetchOriginWaitDelay = timeout, grace, 500*time.Millisecond
	t.Cleanup(func() {
		RepoCloneTimeout, RepoCloneGrace, FetchOriginWaitDelay = originalTimeout, originalGrace, originalDelay
	})
}

// stoppedClone checks that the clone ended soon with why, left no process running and no folder behind.
func stoppedClone(t *testing.T, ownerDir string, err error, took time.Duration, why string, pidFiles ...string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), why) || strings.Contains(err.Error(), "$login") {
		t.Errorf("err = %v, want it to say %q and hold no report of the stopped job", err, why)
	}
	if took > 10*time.Second {
		t.Errorf("the clone ended after %s, want within a few seconds", took)
	}
	for _, pidFile := range pidFiles {
		data, readErr := os.ReadFile(pidFile)
		pid, atoiErr := strconv.Atoi(strings.TrimSpace(string(data)))
		if readErr != nil || atoiErr != nil {
			t.Fatalf("no pid in %s: %v %v", pidFile, readErr, atoiErr)
		}
		running := true
		for deadline := time.Now().Add(3 * time.Second); running && time.Now().Before(deadline); {
			if running = syscall.Kill(pid, 0) == nil; running {
				time.Sleep(50 * time.Millisecond)
			}
		}
		if running {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Errorf("process %d of the clone still runs", pid)
		}
	}
	if entries, _ := os.ReadDir(ownerDir); len(entries) != 0 {
		t.Errorf("the stopped clone left %v", entries)
	}
}

// The script that runs as the agent user stops the clone, and all it started, itself: on the hosted image a
// kill from nairid's user cannot reach them. nairid's own limit is set far off here.
func TestCloneRepoAsAgentUser_StopsItsOwnCloneAtItsTimeLimit(t *testing.T) {
	ownerDir, _ := hostedCloneSetup(t)
	gitPID, childPID := hangingGit(t, "")
	setCloneLimits(t, 3*time.Second, 30*time.Second)

	started := time.Now()
	err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress, testDiskFull)

	why := "Stopped the clone: it took more than 3 seconds"
	stoppedClone(t, ownerDir, err, time.Since(started), why, gitPID, childPID)
}

func TestCloneRepoAsAgentUser_StopsItsOwnCloneWhenTheDiskFills(t *testing.T) {
	ownerDir, fake := hostedCloneSetup(t)
	gitPID, childPID := hangingGit(t, "echo 95 > "+fake.DiskFile())
	setCloneLimits(t, time.Minute, time.Minute)

	started := time.Now()
	err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress, testDiskFull)

	stoppedClone(t, ownerDir, err, time.Since(started), "Stopped the clone: the disk is 95% full", gitPID, childPID)
}

func TestCloneRepoAsAgentUser_ReadsTheRealDisk(t *testing.T) {
	ownerDir, fake := hostedCloneSetup(t)
	fake.UseRealDisk(t)
	gitPID, childPID := hangingGit(t, "")
	setCloneLimits(t, time.Minute, time.Minute)

	started := time.Now()
	err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress, 0)

	stoppedClone(t, ownerDir, err, time.Since(started), "Stopped the clone: the disk is ", gitPID, childPID)
	df, dfErr := exec.Command("df", "-P", ownerDir).Output()
	lines := strings.Split(strings.TrimSpace(string(df)), "\n")
	fields := strings.Fields(lines[len(lines)-1])
	if dfErr != nil || len(fields) < 4 {
		t.Fatalf("df -P: %v %q", dfErr, df)
	}
	used, _ := strconv.Atoi(fields[2])
	available, _ := strconv.Atoi(fields[3])
	want := (used*100 + used + available - 1) / (used + available)
	match := regexp.MustCompile(`the disk is ([0-9]+)% full`).FindStringSubmatch(fmt.Sprint(err))
	if got, _ := strconv.Atoi(match[min(1, len(match)-1)]); len(match) < 2 || got < want-1 || got > want+1 {
		t.Errorf("err = %v, want the disk %d%% full, as df shows it", err, want)
	}
}

// Should the script itself hang, nairid stops waiting for it after the grace.
func TestCloneRepoAsAgentUser_GivesUpOnTheScriptAfterTheGrace(t *testing.T) {
	ownerDir, _ := hostedCloneSetup(t)
	testsupport.PutFirstOnPath(t, "date", "#!/bin/sh\necho 1000\n")
	hangingGit(t, "")
	setCloneLimits(t, time.Second, time.Second)

	started := time.Now()
	err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress, testDiskFull)

	if err == nil || !strings.Contains(err.Error(), "did not end within 2s") {
		t.Errorf("err = %v, want nairid to give up after 2s", err)
	}
	if took := time.Since(started); took > 10*time.Second {
		t.Errorf("nairid gave up after %s", took)
	}
}

// The agent user's own git config can make the clone print anything, the login too.
func TestCloneRepoAsAgentUser_ErrorHoldsOnlyTheEndOfTheOutputWithTheLoginMasked(t *testing.T) {
	ownerDir, _ := hostedCloneSetup(t)
	testsupport.PutFirstOnPath(t, "git", "#!/bin/sh\n{ echo \"first $GH_TOKEN\"\n"+
		"head -c 100000 /dev/zero | tr '\\000' x\necho; echo \"last $GH_TOKEN\"; } >&2\nexit 1\n")
	logs := testsupport.CaptureLog(t)

	err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress, testDiskFull)

	if err == nil {
		t.Fatal("the clone succeeded")
	}
	if text := err.Error(); len(text) > maxCloneOutput+100 || strings.Contains(text, testLogin) ||
		!strings.HasSuffix(text, "last ***") {
		t.Errorf("the error is %d bytes, holds the login: %v, ends with %q",
			len(text), strings.Contains(text, testLogin), text[max(0, len(text)-40):])
	}
	if strings.Contains(logs.String(), testLogin) {
		t.Error("the login is in the log")
	}
}

// The kept end starts inside a login, and holds a whole login later, which masking makes shorter.
func TestOutputEnd_DropsALoginCutByTheStartOfWhatIsKept(t *testing.T) {
	output := &outputEnd{keep: maxCloneOutput + len(testLogin)}
	middle := strings.Repeat("y", maxCloneOutput+2-len(testLogin)-10)
	_, _ = output.Write([]byte(strings.Repeat("x", 100) + testLogin + middle + testLogin + strings.Repeat("z", 10)))

	text := output.text(testLogin)

	if strings.Contains(text, testLogin[5:]) || !strings.HasSuffix(text, "***zzzzzzzzzz") {
		t.Errorf("kept %q ... %q", text[:min(30, len(text))], text[max(0, len(text)-20):])
	}
}

// Something can come to the repo's folder between the script's check and its move, and the move then puts the
// clone into it. The script says so and changes nothing more.
func TestCloneRepoAsAgentUser_FailsWhenTheMoveDoesNotGiveTheClone(t *testing.T) {
	realMv, err := exec.LookPath("mv")
	if err != nil {
		t.Fatal(err)
	}
	for _, put := range []string{"folder", "link"} {
		t.Run(put, func(t *testing.T) {
			ownerDir, _ := hostedCloneSetup(t)
			outside := resolvedTempDir(t)
			create := "mkdir ./web && echo agent-work > ./web/work.txt"
			if put == "link" {
				create = "ln -s " + outside + " ./web"
			}
			testsupport.PutFirstOnPath(t, "mv", "#!/bin/sh\n"+create+"\nexec "+realMv+" \"$@\"\n")

			err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress, testDiskFull)

			if err == nil || !strings.Contains(err.Error(), "web does not hold the clone after the move") {
				t.Errorf("err = %v, want the move to fail", err)
			}
			movedInto := outside
			if put == "folder" {
				movedInto = filepath.Join(ownerDir, "web")
				if data, _ := os.ReadFile(filepath.Join(movedInto, "work.txt")); string(data) != "agent-work\n" {
					t.Errorf("the agent's file holds %q", data)
				}
			}
			if !exists(filepath.Join(movedInto, webTempName, ".git", "HEAD")) {
				t.Error("the clone moved into the folder was not left as it is")
			}
		})
	}
}

func TestRemoveCloneLeftover(t *testing.T) {
	ownerDir, fake := hostedCloneSetup(t)
	writeTestFile(t, filepath.Join(ownerDir, webTempName, ".git", "half"))
	kept := filepath.Join(resolvedTempDir(t), "keep.txt")
	writeTestFile(t, kept)
	if err := os.Symlink(filepath.Dir(kept), filepath.Join(ownerDir, ".cli+nairid-clone")); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(resolvedTempDir(t), "acme")
	if err := os.Symlink(ownerDir, link); err != nil {
		t.Fatal(err)
	}

	if err := RemoveCloneLeftover(link, webTempName); err == nil {
		t.Error("removed through a link")
	}
	for _, tempName := range []string{webTempName, ".cli+nairid-clone"} {
		if err := RemoveCloneLeftover(ownerDir, tempName); err != nil {
			t.Errorf("RemoveCloneLeftover(%s): %v", tempName, err)
		}
	}

	if entries, _ := os.ReadDir(ownerDir); len(entries) != 0 {
		t.Errorf("left %v", entries)
	}
	if !exists(kept) {
		t.Error("the file behind the link was removed")
	}
	if !strings.Contains(fake.SudoCalls(), "rm -rf") {
		t.Error("the leftover was not removed through sudo")
	}
}

func TestCloneRepoAsAgentUser_OnlyAsTheAgentUser(t *testing.T) {
	ownerDir, fake := hostedCloneSetup(t)
	t.Setenv("AGENT_EXEC_USER", "")

	if err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress, testDiskFull); err == nil {
		t.Error("the clone ran with no agent user")
	}
	if calls := fake.GitArgs(); len(calls) != 0 || fake.SudoCalls() != "" {
		t.Errorf("git ran %v with no agent user", calls)
	}
}

func TestIsCloneOf(t *testing.T) {
	ownerDir, fake := hostedCloneSetup(t)
	if err := CloneRepoAsAgentUser(ownerDir, webTempName, "web", webAddress, testDiskFull); err != nil {
		t.Fatalf("CloneRepoAsAgentUser: %v", err)
	}
	clone := filepath.Join(ownerDir, "web")
	plain := filepath.Join(clone, "docs")
	writeTestFile(t, filepath.Join(plain, "readme.txt"))
	notARepo := filepath.Join(resolvedTempDir(t), "web")
	writeTestFile(t, filepath.Join(notARepo, "work.txt"))
	callsBefore := len(fake.GitEnv())

	for _, tc := range []struct {
		dir, address string
		want         bool
	}{
		{clone, webAddress, true},
		{clone, otherAddress, false},
		{plain, webAddress, false},
		{notARepo, webAddress, false},
	} {
		if got, _ := IsCloneOf(tc.dir, tc.address); got != tc.want {
			t.Errorf("IsCloneOf(%s, %s) = %v, want %v", tc.dir, tc.address, got, tc.want)
		}
	}
	for _, env := range fake.GitEnv()[callsBefore:] {
		if !strings.HasPrefix(env, "HOME=/home/agentrunner ") || strings.Contains(env, testLogin) {
			t.Errorf("git looked with %q, want the agent user's home and no login", env)
		}
	}
	for _, look := range []string{"'rev-parse' '--show-toplevel'", "'config' '--get' 'remote.origin.url'"} {
		if !strings.Contains(fake.SudoCalls(), look) {
			t.Errorf("%s did not run through sudo", look)
		}
	}
}

func TestListRepoFolders_ListsFoldersOnly(t *testing.T) {
	ownerDir, _ := hostedCloneSetup(t)
	for _, folder := range []string{"api", "old", ".hidden"} {
		writeTestFile(t, filepath.Join(ownerDir, folder, "file.txt"))
	}
	writeTestFile(t, filepath.Join(ownerDir, "notes.txt"))
	if err := os.Symlink(filepath.Join(ownerDir, "old"), filepath.Join(ownerDir, "linked")); err != nil {
		t.Fatal(err)
	}

	folders, err := ListRepoFolders(ownerDir)

	slices.Sort(folders)
	if err != nil || strings.Join(folders, ",") != ".hidden,api,old" {
		t.Errorf("ListRepoFolders = %v, %v; want .hidden, api and old", folders, err)
	}
}
