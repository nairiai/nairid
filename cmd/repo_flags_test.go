//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nairid/clients"
	"nairid/core/env"
	"nairid/handlers"
	"nairid/internal/testsupport"
	"nairid/models"
	"nairid/usecases"
	"nairid/utils"
)

// recordingGit is a git first on PATH that writes the folder it runs in and its arguments, never its
// environment, then runs the real git with no system or user config. https://github.com/<owner>/<repo>.git and
// https://gitlab.com/<owner>/<repo>.git read from local bare repos, and only the file transport is allowed, so
// nothing leaves this machine.
type recordingGit struct {
	calls   string
	remotes string
	realGit string
}

func installRecordingGit(t *testing.T) *recordingGit {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	g := &recordingGit{calls: filepath.Join(dir, "calls.log"), remotes: filepath.Join(dir, "remotes"), realGit: realGit}
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	var rewrites []string
	for _, host := range []string{"github.com", "gitlab.com"} {
		rewrites = append(rewrites, "-c", shellQuoted("url.file://"+filepath.Join(g.remotes, host)+"/.insteadOf=https://"+host+"/"))
	}
	// git remote get-url shows a rewritten address, so it alone runs without the rewrites.
	script := "#!/bin/sh\nprintf '%s: %s\\n' \"$(pwd -P)\" \"$*\" >> " + shellQuoted(g.calls) + "\n" +
		"export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_ALLOW_PROTOCOL=file\n" +
		"[ \"$1 $2\" = 'remote get-url' ] && exec " + shellQuoted(realGit) + " \"$@\"\n" +
		"exec " + shellQuoted(realGit) + " " + strings.Join(rewrites, " ") + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return g
}

func shellQuoted(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// run runs the real git in dir, unrecorded, and fails the test if git fails.
func (g *recordingGit) run(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command(g.realGit, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_ALLOW_PROTOCOL=file",
		"GIT_TERMINAL_PROMPT=0", "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test", "GIT_COMMITTER_NAME=test",
		"GIT_COMMITTER_EMAIL=test@test")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// repo makes the folder dir a git repository with one commit on main and origin set to address. A GitHub or
// GitLab https address gets its bare repo here, holding that commit, unless a disk that ignores case has it
// already. An empty address sets no origin.
func (g *recordingGit) repo(t *testing.T, dir, address string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	g.run(t, filepath.Dir(dir), "init", "-q", "-b", "main", dir)
	g.run(t, dir, "commit", "-q", "--allow-empty", "-m", "base")
	if address == "" {
		return dir
	}
	for _, host := range []string{"github.com", "gitlab.com"} {
		path, found := strings.CutPrefix(address, "https://"+host+"/")
		remote := filepath.Join(g.remotes, host, path)
		if _, err := os.Stat(remote); found && errors.Is(err, os.ErrNotExist) {
			if err := os.MkdirAll(remote, 0o755); err != nil {
				t.Fatal(err)
			}
			g.run(t, remote, "init", "-q", "--bare", "-b", "main")
			g.run(t, dir, "push", "-q", remote, "main")
		}
	}
	g.run(t, dir, "remote", "add", "origin", address)
	return dir
}

// githubRepo makes the folder <parent>/<owner>-<repo>, a clone of github.com/<owner>/<repo>.
func (g *recordingGit) githubRepo(t *testing.T, parent, name string) string {
	t.Helper()
	return g.repo(t, filepath.Join(parent, strings.ReplaceAll(name, "/", "-")), "https://github.com/"+name+".git")
}

// recorded is every git call since the last one, as "<folder>: <arguments>".
func (g *recordingGit) recorded(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(g.calls)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(g.calls); err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// repoFlagsTest isolates a start from this machine: no git config, no repo mode left over, a fake gh, a home
// folder of its own, and nairid started in an empty folder. It returns the folder the repos go in.
func repoFlagsTest(t *testing.T) (*recordingGit, string) {
	t.Helper()
	isolateRepoContextTest(t, "")
	g := installRecordingGit(t)
	testsupport.InstallFakeCLI(t, "gh")
	t.Setenv("GH_TOKEN", "")
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	return g, parent
}

type homeRepoStart struct {
	appState   *models.AppState
	gitUseCase *usecases.GitUseCase
}

// startHomeRepo runs what nairid runs on the home repo at start, in its order: the repo context and identifier
// in NewCmdRunner, then the git checks in main. It gives the error of those checks.
func startHomeRepo(t *testing.T, repoFlag string) (homeRepoStart, error) {
	t.Helper()
	repoContext, err := resolveRepositoryContext(repoFlag, clients.NewGitClient())
	if err != nil {
		t.Fatal(err)
	}
	gitClient := clients.NewGitClient()
	gitClient.SetRepoPathProvider(func() string { return repoContext.RepoPath })
	repoIdentifier, err := gitClient.GetRepositoryIdentifier()
	if err != nil {
		t.Fatal(err)
	}
	appState := models.NewAppState("agent", filepath.Join(t.TempDir(), "state.json"))
	appState.SetRepositoryContext(repoContext)
	gitUseCase := usecases.NewGitUseCase(gitClient, nil, appState)
	gitUseCase.SetNamespace(env.SanitizeNamespace(repoIdentifier))
	gitUseCase.GithubTokenUpdateHook()
	return homeRepoStart{appState, gitUseCase}, gitUseCase.ValidateGitEnvironment()
}

// newLogLines gives what step logs.
func newLogLines(logs *testsupport.LogBuffer, step func()) string {
	before := len(logs.String())
	step()
	return logs.String()[before:]
}

// pushGuardCalls are the git calls that put nairid's pre-push hook into a repository, all of them reads.
var pushGuardCalls = []string{"config --get core.hooksPath", "rev-parse --git-path hooks", "grep --cached -q -F filter=lfs -- :(glob)**/.gitattributes"}

// The git calls of a start with one --repo, up to its pre-push hook, recorded on the code before --repo could be
// given several times. A repo that is not on github.com starts. The steps for several --repo run no git, log
// nothing and write nothing.
func TestOneRepoFlag_StartRunsTheSameGitAsBefore(t *testing.T) {
	g, parent := repoFlagsTest(t)
	home := g.repo(t, filepath.Join(parent, "api"), "https://gitlab.com/acme/api.git")
	repoFlags := []string{home}
	logs := testsupport.CaptureLog(t)

	var folders []repoFolder
	var checkErr, lockErr, readableErr, guardErr error
	var jobFolders *usecases.AgentJobFolders
	var locks []*utils.DirLock
	logged := newLogLines(logs, func() { folders, checkErr = checkRepoFolders(repoFlags, false) })
	start, err := startHomeRepo(t, homeRepoFlag(repoFlags))
	logged += newLogLines(logs, func() {
		jobFolders = startJobFoldersInRepoFolders(start.gitUseCase, func(handlers.JobFolderMaker) {
			t.Error("one --repo got job folders")
		}, folders)
		locks, lockErr = lockOtherRepoFolders(folders, "")
		readableErr = checkOtherReposReadable(folders)
		guardErr = guardRepoFolders(start.gitUseCase, folders)
	})
	hookPath := filepath.Join(home, ".git", "hooks", "pre-push")
	if _, err := os.Lstat(hookPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the steps for several --repo wrote the home repo's pre-push hook: %v", err)
	}
	start.gitUseCase.InstallPushGuard()

	if err != nil {
		t.Fatalf("a start with one --repo on gitlab.com should pass its checks: %v", err)
	}
	if got := start.appState.GetRepositoryContext().RepositoryIdentifier; got != "gitlab.com/acme/api" {
		t.Errorf("the agent is named %q, want gitlab.com/acme/api", got)
	}
	want := []string{
		home + ": remote get-url origin",
		home + ": rev-parse --git-dir",
		home + ": rev-parse --show-toplevel",
		home + ": remote -v",
		home + ": remote get-url origin",
		home + ": ls-remote origin HEAD",
		home + ": remote get-url origin",
	}
	for _, call := range pushGuardCalls {
		want = append(want, home+": "+call)
	}
	if got := g.recorded(t); !slices.Equal(got, want) {
		t.Errorf("git calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !hasPushGuard(t, home) {
		t.Error("the home repo has no pre-push hook of nairid")
	}
	if folders != nil || checkErr != nil || jobFolders != nil || locks != nil || lockErr != nil || readableErr != nil ||
		guardErr != nil {
		t.Errorf("one --repo went through the steps for several: %v %v %v %v %v %v %v",
			folders, checkErr, jobFolders, locks, lockErr, readableErr, guardErr)
	}
	if logged != "" {
		t.Errorf("the steps for several --repo logged with one:\n%s", logged)
	}
}

// hasPushGuard says whether the repository at dir has nairid's pre-push hook.
func hasPushGuard(t *testing.T, dir string) bool {
	t.Helper()
	hook, err := os.ReadFile(filepath.Join(dir, ".git", "hooks", "pre-push"))
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.HasPrefix(string(hook), "#!/bin/sh\n# nairid pre-push guard\n")
}

func TestNoRepoFlag_RunsNothingNew(t *testing.T) {
	g, _ := repoFlagsTest(t)
	logs := testsupport.CaptureLog(t)

	folders, err := checkRepoFolders(nil, false)

	if folders != nil || err != nil || homeRepoFlag(nil) != "" {
		t.Errorf("no --repo gave %v, %v and the home repo %q", folders, err, homeRepoFlag(nil))
	}
	if calls := g.recorded(t); calls != nil || logs.String() != "" {
		t.Errorf("no --repo ran git %v or logged:\n%s", calls, logs.String())
	}
}

func TestRepoFlags_TheFirstIsTheHomeRepoAndNamesTheAgentUnlessNairiAgentIDIsSet(t *testing.T) {
	g, parent := repoFlagsTest(t)
	api := g.githubRepo(t, parent, "acme/api")
	g.githubRepo(t, parent, "acme/web")
	t.Chdir(parent)
	t.Setenv("NAIRI_CONFIG_DIR", t.TempDir())
	t.Setenv("NAIRI_AGENT_ID", "")
	t.Setenv("EKSEC_AGENT_ID", "")
	envManager, err := env.NewEnvManager()
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		repoFlags []string
		home      string
		names     []string
	}{
		{[]string{api, "./acme-web"}, "github.com/acme/api", []string{"acme/api", "acme/web"}},
		{[]string{"acme-web", api}, "github.com/acme/web", []string{"acme/web", "acme/api"}},
	} {
		logs := testsupport.CaptureLog(t)
		folders, err := checkRepoFolders(tt.repoFlags, false)
		if err != nil {
			t.Fatalf("%v: %v", tt.repoFlags, err)
		}
		var names []string
		for _, folder := range folders {
			names = append(names, folder.name.String())
			if !filepath.IsAbs(folder.path) || filepath.Base(folder.path) != strings.ReplaceAll(folder.name.String(), "/", "-") {
				t.Errorf("%s is worked in at %s", folder, folder.path)
			}
		}
		if !slices.Equal(names, tt.names) {
			t.Errorf("%v gave the repos %v, want %v", tt.repoFlags, names, tt.names)
		}
		if wantLine := "📦 2 repositories from --repo, the home repository first: " + strings.Join(tt.names, ", "); !strings.Contains(logs.String(), wantLine) {
			t.Errorf("the start did not log %q:\n%s", wantLine, logs.String())
		}

		start, err := startHomeRepo(t, homeRepoFlag(tt.repoFlags))
		if err != nil {
			t.Fatal(err)
		}
		repoContext := start.appState.GetRepositoryContext()
		if repoContext.RepoPath != folders[0].path || repoContext.RepositoryIdentifier != tt.home {
			t.Errorf("%v started in %s as %s, want %s as %s", tt.repoFlags, repoContext.RepoPath,
				repoContext.RepositoryIdentifier, folders[0].path, tt.home)
		}
		headers := socketHandshakeHeaders("key", "ccagent", repoContext.RepositoryIdentifier, repoContext.RepositoryIdentifier)
		if headers["X-CCAGENT-REPO"][0] != tt.home {
			t.Errorf("the agent registers as %v, want %s", headers["X-CCAGENT-REPO"], tt.home)
		}
		namespace, err := env.ResolveInstanceNamespace(envManager, repoContext.RepositoryIdentifier)
		if err != nil || namespace != env.SanitizeNamespace(tt.home) {
			t.Errorf("the agent's name is %q (%v), want the home repo's", namespace, err)
		}
		t.Setenv("NAIRI_AGENT_ID", "backend-bot")
		if namespace, _ := env.ResolveInstanceNamespace(envManager, repoContext.RepositoryIdentifier); namespace != "backend-bot" {
			t.Errorf("with NAIRI_AGENT_ID set the agent's name is %q, want backend-bot", namespace)
		}
		t.Setenv("NAIRI_AGENT_ID", "")
	}
}

func TestRepoFlags_SixAreRefusedAndFiveStart(t *testing.T) {
	g, parent := repoFlagsTest(t)
	var repoFlags []string
	for _, name := range []string{"api", "web", "docs", "app", "infra", "extra"} {
		repoFlags = append(repoFlags, g.githubRepo(t, parent, "acme/"+name))
	}

	_, err := checkRepoFolders(repoFlags, false)

	want := "an agent can have at most 5 GitHub repositories: give --repo at most 5 times, not 6"
	if err == nil || err.Error() != want {
		t.Errorf("six --repo gave %v, want %q", err, want)
	}
	if calls := g.recorded(t); calls != nil {
		t.Errorf("six --repo ran git before they were refused: %v", calls)
	}
	if folders, err := checkRepoFolders(repoFlags[:5], false); err != nil || len(folders) != 5 {
		t.Errorf("five --repo gave %d folders and %v", len(folders), err)
	}
}

func TestRepoFlags_AHostedAgentsKeyTakesOneRepo(t *testing.T) {
	g, parent := repoFlagsTest(t)
	api := g.githubRepo(t, parent, "acme/api")
	web := g.githubRepo(t, parent, "acme/web")

	_, err := checkRepoFolders([]string{api, web}, true)

	want := "nairid with a hosted agent's key takes one --repo: a hosted agent gets its other repositories from Nairi"
	if err == nil || err.Error() != want {
		t.Errorf("a hosted key with two --repo gave %v, want %q", err, want)
	}
	if folders, err := checkRepoFolders([]string{api}, true); folders != nil || err != nil {
		t.Errorf("a hosted key with one --repo gave %v, %v, want a start as before", folders, err)
	}
	if calls := g.recorded(t); calls != nil {
		t.Errorf("a hosted key ran git: %v", calls)
	}
}

// readOnlyStartCalls are the only git calls the checks of several --repo may run in a folder.
var readOnlyStartCalls = []string{"rev-parse --git-dir", "rev-parse --show-toplevel", "remote get-url origin", "ls-remote origin HEAD"}

func TestRepoFlags_AFolderThatCannotBeUsedStopsTheStartAndNamesItsFlag(t *testing.T) {
	g, parent := repoFlagsTest(t)
	api := g.githubRepo(t, parent, "acme/api")
	web := g.githubRepo(t, parent, "acme/web")
	if err := os.WriteFile(filepath.Join(parent, "notes.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Join(parent, "plain"), filepath.Join(web, "src")} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(web, filepath.Join(parent, "web-link")); err != nil {
		t.Fatal(err)
	}
	g.repo(t, filepath.Join(parent, "no-origin"), "")
	g.repo(t, filepath.Join(parent, "gitlab-web"), "https://gitlab.com/acme/web.git")
	g.repo(t, filepath.Join(parent, "ssh-web"), "ssh://git@github.com/acme/web.git")
	g.repo(t, filepath.Join(parent, "dot-web"), "https://github.com/acme/web..git")
	g.repo(t, filepath.Join(parent, "other-web"), "https://github.com/other/web.git")
	g.repo(t, filepath.Join(parent, "upper-api"), "https://github.com/ACME/API.git")
	g.repo(t, filepath.Join(parent, "spelled-web"), "https://github.com/Acme/web.git")
	t.Chdir(parent)
	notOnGitHub := "the repository's origin is not on github.com. When --repo is given more than once, every repository must be on github.com"

	for _, tt := range []struct {
		name      string
		repoFlags []string
		want      string
	}{
		{"an empty value", []string{api, ""}, `--repo "": the folder is missing`},
		{"a folder that does not exist", []string{api, "../nope"},
			`--repo "../nope": the folder ` + filepath.Join(filepath.Dir(parent), "nope") + ` does not exist`},
		{"a file", []string{api, "notes.txt"}, `--repo "notes.txt": ` + filepath.Join(parent, "notes.txt") + ` is not a folder`},
		{"a folder that is not a git repository", []string{api, "plain"},
			`--repo "plain": the folder ` + filepath.Join(parent, "plain") + ` is not a git repository`},
		{"a folder inside a repository", []string{api, "acme-web/src"},
			`--repo "acme-web/src": the folder ` + filepath.Join(web, "src") + ` is not the top folder of its git repository`},
		{"a link to a repository, as for the home repo", []string{api, "web-link"},
			`--repo "web-link": the folder ` + filepath.Join(parent, "web-link") + ` is not the top folder of its git repository`},
		{"an absolute path with a slash at the end, as for the home repo", []string{api, web + "/"},
			`--repo "` + web + `/": the folder ` + web + `/ is not the top folder of its git repository`},
		{"a repository without origin", []string{api, "no-origin"}, `--repo "no-origin": the repository has no remote called origin`},
		{"a repository on gitlab.com", []string{api, "gitlab-web"},
			`--repo "gitlab-web": ` + notOnGitHub},
		{"a home repository on gitlab.com", []string{"gitlab-web", api}, `--repo "gitlab-web": ` + notOnGitHub},
		{"an origin address nairid does not read", []string{api, "ssh-web"},
			`--repo "ssh-web": nairid cannot read the address of the repository's origin: give it as https://github.com/owner/repo or git@github.com:owner/repo`},
		{"a repo name nairid cannot make a folder of", []string{api, "dot-web"},
			`--repo "dot-web": the repository's origin on github.com cannot be used: the repo has a name that may not end with '.', which Windows drops`},
		{"a repository of another owner", []string{api, "other-web"},
			`--repo "other-web" is the repository other/web, of another owner than the first --repo, acme/api: all repositories of one agent must have one owner`},
		{"one folder by two paths", []string{api, "acme-api"},
			`--repo "` + api + `" and --repo "acme-api" are both the repository acme/api: give each repository once`},
		{"one repository in two clones, in other case", []string{api, "acme-web", "upper-api"},
			`--repo "` + api + `" and --repo "upper-api" are both the repository ACME/API: give each repository once`},
		{"one owner spelled in two ways", []string{api, "spelled-web"},
			"the --repo folders cannot be used together: the first and the second repo spell one owner in two ways: on a Mac both are one folder"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g.recorded(t)
			folders, err := checkRepoFolders(tt.repoFlags, false)
			if err == nil || err.Error() != tt.want {
				t.Errorf("got %v\nwant %s", err, tt.want)
			}
			if folders != nil {
				t.Errorf("a refused start gave folders %v", folders)
			}
			for _, call := range g.recorded(t) {
				_, args, _ := strings.Cut(call, ": ")
				if !slices.Contains(readOnlyStartCalls, args) {
					t.Errorf("the check ran %q", call)
				}
			}
		})
	}
}

func TestRepoFlags_FoldersWithSpacesSSHOriginsAndRelativePathsStart(t *testing.T) {
	g, parent := repoFlagsTest(t)
	api := g.githubRepo(t, parent, "acme/api")
	g.repo(t, filepath.Join(parent, "my web"), "https://github.com/acme/web.git")
	g.repo(t, filepath.Join(parent, "docs"), "git@github.com:acme/docs.git")
	t.Chdir(filepath.Join(parent, "my web"))

	folders, err := checkRepoFolders([]string{api, ".", "../docs"}, false)

	if err != nil {
		t.Fatal(err)
	}
	want := []string{api, filepath.Join(parent, "my web"), filepath.Join(parent, "docs")}
	for i, folder := range folders {
		if folder.path != want[i] {
			t.Errorf("%s is worked in at %s, want %s", folder, folder.path, want[i])
		}
	}
	if folders[2].name.String() != "acme/docs" {
		t.Errorf("the origin git@github.com:acme/docs.git is %s", folders[2].name)
	}
}

// folderState is what a person sees of a repository folder: its files, branches and HEAD.
func folderState(t *testing.T, g *recordingGit, dir string) string {
	t.Helper()
	var state strings.Builder
	for _, args := range [][]string{{"status", "--porcelain", "--ignored"}, {"for-each-ref"}, {"symbolic-ref", "HEAD"}, {"worktree", "list", "--porcelain"}} {
		cmd := exec.Command(g.realGit, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		state.Write(out)
	}
	return state.String()
}

// The checks of the start only read every folder, and read repos 2 to 5 on GitHub only after the home repo's
// own checks.
func TestRepoFlags_TheStartOnlyReadsEveryFolder(t *testing.T) {
	g, parent := repoFlagsTest(t)
	api := g.githubRepo(t, parent, "acme/api")
	web := g.githubRepo(t, parent, "acme/web")
	docs := g.githubRepo(t, parent, "acme/docs")
	if err := os.WriteFile(filepath.Join(web, "notes.txt"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := map[string]string{}
	for _, dir := range []string{api, web, docs} {
		before[dir] = folderState(t, g, dir)
	}
	g.recorded(t)

	folders, err := checkRepoFolders([]string{api, web, docs}, false)
	if err != nil {
		t.Fatal(err)
	}
	checkCalls := g.recorded(t)
	if err := checkOtherReposReadable(folders); err != nil {
		t.Fatal(err)
	}
	readableCalls := g.recorded(t)

	var wantCheck, wantReadable []string
	for _, dir := range []string{api, web, docs} {
		for _, args := range []string{"rev-parse --git-dir", "rev-parse --show-toplevel", "remote get-url origin", "remote get-url origin"} {
			wantCheck = append(wantCheck, dir+": "+args)
		}
	}
	for _, dir := range []string{web, docs} {
		wantReadable = append(wantReadable, dir+": remote get-url origin", dir+": ls-remote origin HEAD")
	}
	if !slices.Equal(checkCalls, wantCheck) {
		t.Errorf("the folder checks ran:\n%s\nwant:\n%s", strings.Join(checkCalls, "\n"), strings.Join(wantCheck, "\n"))
	}
	if !slices.Equal(readableCalls, wantReadable) {
		t.Errorf("the GitHub checks ran:\n%s\nwant:\n%s", strings.Join(readableCalls, "\n"), strings.Join(wantReadable, "\n"))
	}
	for dir, state := range before {
		if after := folderState(t, g, dir); after != state {
			t.Errorf("the start changed %s:\nbefore:\n%s\nafter:\n%s", dir, state, after)
		}
	}
}

func TestRepoFlags_ARepoThatCannotBeReadOnGitHubStopsTheStart(t *testing.T) {
	g, parent := repoFlagsTest(t)
	api := g.githubRepo(t, parent, "acme/api")
	g.githubRepo(t, parent, "acme/web")
	g.repo(t, filepath.Join(parent, "docs"), "https://x-access-token:not-a-real-token@github.com/acme/docs.git")
	if err := os.RemoveAll(filepath.Join(g.remotes, "github.com", "acme", "web.git")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(parent)

	for _, tt := range []struct{ flag, want string }{
		{"acme-web", `--repo "acme-web": cannot access remote repository https://github.com/acme/web.git`},
		{"docs", `--repo "docs": remote repository access failed for https://github.com/acme/docs.git`},
	} {
		folders, err := checkRepoFolders([]string{api, tt.flag}, false)
		if err != nil {
			t.Fatalf("the folder checks should pass on this machine: %v", err)
		}
		err = checkOtherReposReadable(folders)
		if err == nil || !strings.HasPrefix(err.Error(), tt.want) {
			t.Errorf("got %v\nwant it to start with %s", err, tt.want)
		}
		if err != nil && strings.Contains(err.Error(), "not-a-real-token") {
			t.Errorf("the message holds the login in the address: %v", err)
		}
	}
}

func TestRepoFlags_EachOtherFolderIsLockedForOneNairid(t *testing.T) {
	g, parent := repoFlagsTest(t)
	lockDir := t.TempDir()
	t.Setenv("TMPDIR", lockDir)
	api := g.githubRepo(t, parent, "acme/api")
	web := g.githubRepo(t, parent, "acme/web")
	docs := g.githubRepo(t, parent, "acme/docs")
	folders, err := checkRepoFolders([]string{api, web, docs}, false)
	if err != nil {
		t.Fatal(err)
	}

	locks, err := lockOtherRepoFolders(folders, "")
	if err != nil || len(locks) != 2 {
		t.Fatalf("got %d locks and %v, want one for each folder after the home one", len(locks), err)
	}
	_, err = lockOtherRepoFolders(folders, "")
	if want := `--repo "` + web + `": another eksecd instance is already running in this path`; err == nil || err.Error() != want {
		t.Errorf("a second nairid on the same folders got %v, want %s", err, want)
	}
	homeLock, err := utils.NewDirLock(api)
	if err != nil {
		t.Fatal(err)
	}
	if err := homeLock.TryLock(); err != nil {
		t.Errorf("the home folder is locked by main, as before, not here: %v", err)
	}
	_ = homeLock.Unlock()
	for _, lock := range locks {
		if filepath.Dir(lock.GetLockPath()) != filepath.Join(os.TempDir(), "eksecd") {
			t.Errorf("a lock file is at %s, not in the temp folder", lock.GetLockPath())
		}
	}
	unlockRepoFolders(locks)

	locks, err = lockOtherRepoFolders(folders, web)
	if err != nil || len(locks) != 1 {
		t.Errorf("started in a folder, nairid got %d locks and %v; the folder it starts in is locked already", len(locks), err)
	}
	unlockRepoFolders(locks)
}

func TestRepoFlags_AJobGetsAJobFolderMadeFromTheFolders(t *testing.T) {
	g, parent := repoFlagsTest(t)
	api := g.githubRepo(t, parent, "acme/api")
	web := g.githubRepo(t, parent, "acme/web")
	if err := os.WriteFile(filepath.Join(web, "notes.txt"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	repoFlags := []string{api, web}
	folders, err := checkRepoFolders(repoFlags, false)
	if err != nil {
		t.Fatal(err)
	}
	start, err := startHomeRepo(t, homeRepoFlag(repoFlags))
	if err != nil {
		t.Fatal(err)
	}
	var set handlers.JobFolderMaker
	jobFolders := startJobFoldersInRepoFolders(start.gitUseCase, func(maker handlers.JobFolderMaker) { set = maker }, folders)
	if jobFolders == nil || set != handlers.JobFolderMaker(jobFolders) {
		t.Fatal("two --repo should give the message handler job folders")
	}
	webBefore := folderState(t, g, web)
	g.recorded(t)

	folder, repos, done, err := jobFolders.MakeJobFolder("job_1")
	if errors.Is(err, usecases.ErrDiskAlmostFull) {
		t.Skip("this machine's disk is almost full")
	}
	if err != nil {
		t.Fatalf("MakeJobFolder: %v", err)
	}
	done()

	if want := filepath.Join(os.Getenv("HOME"), ".eksec_jobs", "github.com__acme__api", "job_1"); folder != want {
		t.Errorf("the job folder is %s, want %s", folder, want)
	}
	if len(repos) != 2 || repos[0].ClonePath != api || repos[1].ClonePath != web ||
		repos[1].WorktreePath != filepath.Join(folder, "acme", "web") {
		t.Errorf("the job's repos are %+v", repos)
	}
	if !jobFolders.HasRepos(repos) || !usecases.JobReposExist(repos) {
		t.Error("the job's repo folders should be worktrees of the --repo folders")
	}
	for _, call := range g.recorded(t) {
		dir, args, _ := strings.Cut(call, ": ")
		if dir != web || slices.Contains(pushGuardCalls, args) {
			continue
		}
		if subcommand, _, _ := strings.Cut(args, " "); !slices.Contains([]string{"fetch", "remote", "worktree"}, subcommand) {
			t.Errorf("making the job folder ran %q in the person's folder", call)
		}
	}
	if !hasPushGuard(t, web) {
		t.Error("the person's folder has no pre-push hook of nairid once a job folder holds a worktree of it")
	}
	webAfter := strings.Split(folderState(t, g, web), "\n")
	for _, line := range strings.Split(webBefore, "\n") {
		if !slices.Contains(webAfter, line) {
			t.Errorf("the person's folder lost %q:\nbefore:\n%s\nafter:\n%s", line, webBefore, strings.Join(webAfter, "\n"))
		}
	}
}

func TestRepoFlags_AFolderWhereNairidDeletesFoldersStopsTheStart(t *testing.T) {
	g, parent := repoFlagsTest(t)
	api := g.githubRepo(t, parent, "acme/api")
	inside := g.githubRepo(t, filepath.Join(os.Getenv("HOME"), ".eksec_worktrees"), "acme/web")
	folders, err := checkRepoFolders([]string{api, inside}, false)
	if err != nil {
		t.Fatal(err)
	}
	start, err := startHomeRepo(t, api)
	if err != nil {
		t.Fatal(err)
	}

	err = guardRepoFolders(start.gitUseCase, folders)

	want := "the --repo folders cannot hold jobs: the clone of acme/web may not be in " +
		filepath.Join(os.Getenv("HOME"), ".eksec_worktrees") + ", where nairid deletes folders"
	if err == nil || err.Error() != want {
		t.Errorf("got %v\nwant %s", err, want)
	}
	for _, dir := range []string{api, inside} {
		if hasPushGuard(t, dir) {
			t.Errorf("the refused start wrote a pre-push hook into %s", dir)
		}
	}
}

var fiveRepoNames = []string{"acme/api", "acme/web", "acme/cli", "acme/docs", "acme/site"}

// clonedRepo makes the folder <parent>/<owner>-<repo> as git clone leaves it: origin is
// https://github.com/<owner>/<repo>.git, and the clone knows that origin's default branch is main.
func (g *recordingGit) clonedRepo(t *testing.T, parent, name string) string {
	t.Helper()
	dir := g.githubRepo(t, parent, name)
	g.run(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	g.run(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	return dir
}

// remoteMain is where main is in the GitHub repo name.
func (g *recordingGit) remoteMain(t *testing.T, name string) string {
	t.Helper()
	out, err := exec.Command(g.realGit, "--git-dir", filepath.Join(g.remotes, "github.com", name+".git"), "rev-parse", "main").Output()
	if err != nil {
		t.Fatalf("main of %s: %v", name, err)
	}
	return strings.TrimSpace(string(out))
}

// toolPush runs git push in dir as the coding tool of a job in a job folder runs it: with nairid's push guard
// variable and git's ceiling set.
func toolPush(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"push"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), clients.PushGuardVariable+"=1", clients.GitCeilingVariable+"="+filepath.Dir(filepath.Dir(filepath.Dir(dir))),
		"GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// severalReposStart runs what nairid runs at a start with two or more --repo, in its order, up to the clean-up of
// the job folders: the checks and the job folders in NewCmdRunner, then the locks, the checks, the pre-push hooks
// and the clean-up in main. It gives the error that stops the start.
func severalReposStart(t *testing.T, repoFlags []string) (*usecases.AgentJobFolders, error) {
	t.Helper()
	t.Setenv("TMPDIR", t.TempDir())
	folders, err := checkRepoFolders(repoFlags, false)
	if err != nil {
		return nil, err
	}
	start, err := startHomeRepo(t, homeRepoFlag(repoFlags))
	if err != nil {
		return nil, err
	}
	jobFolders := startJobFoldersInRepoFolders(start.gitUseCase, func(handlers.JobFolderMaker) {}, folders)
	locks, err := lockOtherRepoFolders(folders, "")
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { unlockRepoFolders(locks) })
	if err := checkOtherReposReadable(folders); err != nil {
		return nil, err
	}
	if err := guardRepoFolders(start.gitUseCase, folders); err != nil {
		return nil, err
	}
	start.gitUseCase.InstallPushGuard()
	if err := jobFolders.CleanupOrphanedJobFolders(); err != nil {
		t.Fatal(err)
	}
	return jobFolders, nil
}

// After all its checks the start puts nairid's pre-push hook into every folder, before any job, as into the home
// repo. It reads to do so, and changes nothing else a person sees.
func TestRepoFlags_TheStartPutsThePrePushHookIntoEveryFolder(t *testing.T) {
	g, parent := repoFlagsTest(t)
	var repoFlags []string
	before := map[string]string{}
	for _, name := range fiveRepoNames {
		dir := g.clonedRepo(t, parent, name)
		repoFlags = append(repoFlags, dir)
		before[dir] = folderState(t, g, dir)
	}
	folders, err := checkRepoFolders(repoFlags, false)
	if err != nil {
		t.Fatal(err)
	}
	start, err := startHomeRepo(t, repoFlags[0])
	if err != nil {
		t.Fatal(err)
	}
	g.recorded(t)

	if err := guardRepoFolders(start.gitUseCase, folders); err != nil {
		t.Fatal(err)
	}

	var want []string
	for _, dir := range repoFlags {
		for _, call := range pushGuardCalls {
			want = append(want, dir+": "+call)
		}
	}
	if got := g.recorded(t); !slices.Equal(got, want) {
		t.Errorf("git calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, dir := range repoFlags {
		if !hasPushGuard(t, dir) {
			t.Errorf("%s has no pre-push hook of nairid", dir)
		}
		if after := folderState(t, g, dir); after != before[dir] {
			t.Errorf("the start changed %s:\nbefore:\n%s\nafter:\n%s", dir, before[dir], after)
		}
	}
}

// A start stopped by any check writes no pre-push hook, into no folder.
func TestRepoFlags_AStoppedStartWritesNoPrePushHook(t *testing.T) {
	g, parent := repoFlagsTest(t)
	api := g.clonedRepo(t, parent, "acme/api")
	web := g.clonedRepo(t, parent, "acme/web")
	if err := os.RemoveAll(filepath.Join(g.remotes, "github.com", "acme", "web.git")); err != nil {
		t.Fatal(err)
	}

	_, err := severalReposStart(t, []string{api, web})

	if want := `--repo "` + web + `": cannot access remote repository`; err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Fatalf("got %v, want it to start with %s", err, want)
	}
	for _, dir := range []string{api, web} {
		if hasPushGuard(t, dir) {
			t.Errorf("the stopped start wrote a pre-push hook into %s", dir)
		}
	}
}

// With 2 and with 5 --repo, a push to the default branch by the coding tool is refused from every repo folder of
// a job folder, and the push of the job's branch goes through.
func TestRepoFlags_APushToTheDefaultBranchFromEveryRepoFolderOfAJobFolderIsRefused(t *testing.T) {
	tried, refused := 0, 0
	for _, count := range []int{2, 5} {
		t.Run(fmt.Sprintf("%d --repo", count), func(t *testing.T) {
			g, parent := repoFlagsTest(t)
			var repoFlags []string
			for _, name := range fiveRepoNames[:count] {
				repoFlags = append(repoFlags, g.clonedRepo(t, parent, name))
			}
			jobFolders, err := severalReposStart(t, repoFlags)
			if err != nil {
				t.Fatal(err)
			}

			_, repos, done, err := jobFolders.MakeJobFolder("job_1")
			if err != nil {
				t.Fatal(err)
			}
			done()
			if len(repos) != count {
				t.Fatalf("the job folder has %d repos, want %d", len(repos), count)
			}
			for i, repo := range repos {
				g.run(t, repo.WorktreePath, "commit", "-q", "--allow-empty", "-m", "agent work")
				before := g.remoteMain(t, fiveRepoNames[i])
				tried++
				out, err := toolPush(repo.WorktreePath, "origin", "HEAD:main")
				if err != nil && strings.Contains(out, "nairid refused this push: main is the default branch") &&
					g.remoteMain(t, fiveRepoNames[i]) == before {
					refused++
				} else {
					t.Errorf("the push to main from %s was not refused by nairid's hook: %v\n%s", repo.Repo, err, out)
				}
				if out, err := toolPush(repo.WorktreePath, "origin", "HEAD:refs/heads/"+repo.BranchName); err != nil {
					t.Errorf("the push of the job's branch from %s failed: %v\n%s", repo.Repo, err, out)
				}
			}
		})
	}
	t.Logf("pushes to the default branch tried from a repo folder of a job folder: %d, refused: %d", tried, refused)
	if tried != 7 || refused != tried {
		t.Errorf("tried %d pushes and %d were refused, want 7 and 7", tried, refused)
	}
}

// A folder with a pre-push hook of its own keeps it as it is, and nairid warns once that it has no hook there, as
// for the home repo. A push to the default branch from that repo folder is then not stopped by nairid.
func TestRepoFlags_AFolderWithItsOwnPrePushHookKeepsItAndIsNotGuardedByNairid(t *testing.T) {
	g, parent := repoFlagsTest(t)
	logs := testsupport.CaptureLog(t)
	var repoFlags []string
	for _, name := range fiveRepoNames {
		repoFlags = append(repoFlags, g.clonedRepo(t, parent, name))
	}
	ownHookPath := filepath.Join(repoFlags[2], ".git", "hooks", "pre-push")
	ran := filepath.Join(t.TempDir(), "ran")
	ownHook := "#!/bin/sh\necho ran >> " + shellQuoted(ran) + "\nexit 0\n"
	if err := os.WriteFile(ownHookPath, []byte(ownHook), 0o755); err != nil {
		t.Fatal(err)
	}

	jobFolders, err := severalReposStart(t, repoFlags)
	if err != nil {
		t.Fatal(err)
	}
	_, repos, done, err := jobFolders.MakeJobFolder("job_1")
	if err != nil {
		t.Fatal(err)
	}
	done()

	if hook, err := os.ReadFile(ownHookPath); err != nil || string(hook) != ownHook {
		t.Errorf("the folder's own pre-push hook changed: %v\n%s", err, hook)
	}
	warning := "No pre-push hook against pushes to the default branch: the repository has its own pre-push hook, " + ownHookPath
	if got := strings.Count(logs.String(), warning); got != 1 {
		t.Errorf("warned %d times about the folder's own hook, want once:\n%s", got, logs.String())
	}
	for i, repo := range repos {
		g.run(t, repo.WorktreePath, "commit", "-q", "--allow-empty", "-m", "agent work")
		out, err := toolPush(repo.WorktreePath, "origin", "HEAD:main")
		refusedByNairid := err != nil && strings.Contains(out, "nairid refused this push")
		if i == 2 {
			if refusedByNairid || err != nil {
				t.Errorf("the push from the folder with its own hook: %v\n%s", err, out)
			}
			if _, err := os.Stat(ran); err != nil {
				t.Errorf("the folder's own hook did not run: %v", err)
			}
		} else if !refusedByNairid {
			t.Errorf("the push to main from %s was not refused by nairid's hook: %v\n%s", repo.Repo, err, out)
		}
	}
}

// When no job owns a job folder and all its work is on GitHub, the job folders' clean-up removes it and its
// worktree in each folder. Nothing is lost: the job's branch stays in each folder after the home one, as nothing
// deletes a branch there.
func TestRepoFlags_AJobFolderNoJobOwnsIsRemovedAndItsBranchStaysInTheOtherFolders(t *testing.T) {
	g, parent := repoFlagsTest(t)
	api := g.clonedRepo(t, parent, "acme/api")
	web := g.clonedRepo(t, parent, "acme/web")
	jobFolders, err := severalReposStart(t, []string{api, web})
	if err != nil {
		t.Fatal(err)
	}
	folder, repos, done, err := jobFolders.MakeJobFolder("job_1")
	if err != nil {
		t.Fatal(err)
	}
	done()
	if state := folderState(t, g, web); !strings.Contains(state, "worktree "+repos[1].WorktreePath+"\n") {
		t.Fatalf("the person's folder does not list the job's worktree:\n%s", state)
	}

	if err := jobFolders.CleanupOrphanedJobFolders(); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Lstat(folder); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the job folder no job owns is still there: %v", err)
	}
	if state := folderState(t, g, web); strings.Contains(state, repos[1].WorktreePath) {
		t.Errorf("the person's folder still lists the job's worktree:\n%s", state)
	}
	g.run(t, web, "rev-parse", "--verify", "--quiet", "refs/heads/"+repos[1].BranchName)
}
