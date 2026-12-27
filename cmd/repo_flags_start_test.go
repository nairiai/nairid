package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strings"
	"testing"

	"github.com/jessevdk/go-flags"

	"nairid/handlers"
	"nairid/models"
	"nairid/usecases"
)

func TestRepoFlag_KeepsEveryValueInOrderAndTheFirstIsTheHomeRepo(t *testing.T) {
	for _, tt := range []struct {
		args []string
		want []string
		home string
	}{
		{nil, nil, ""},
		{[]string{"--repo", "api"}, []string{"api"}, "api"},
		{[]string{"--repo", ""}, []string{""}, ""},
		{[]string{"--repo", "api", "--repo", "../my web"}, []string{"api", "../my web"}, "api"},
		{[]string{"--repo=web", "--agent", "codex", "--repo", "api"}, []string{"web", "api"}, "web"},
	} {
		var opts Options
		if _, err := flags.ParseArgs(&opts, tt.args); err != nil {
			t.Fatalf("%v: %v", tt.args, err)
		}
		if !slices.Equal(opts.Repo, tt.want) || homeRepoFlag(opts.Repo) != tt.home {
			t.Errorf("%v gave %q with the home repo %q, want %q and %q", tt.args, opts.Repo, homeRepoFlag(opts.Repo), tt.want, tt.home)
		}
	}
}

func TestRepoFlag_HelpSaysHowManyTimesItCanBeGiven(t *testing.T) {
	var opts Options
	var help bytes.Buffer
	flags.NewParser(&opts, flags.Default).WriteHelp(&help)

	text := strings.Join(strings.Fields(help.String()), " ")
	for _, want := range []string{
		fmt.Sprintf("Give it up to %d times for an agent with several GitHub repositories of one owner", usecases.MaxAgentRepos),
		"the first is the home repository and names the agent, unless NAIRI_AGENT_ID is set",
		"If not provided, nairid uses the current directory if it is the top folder of a git repository, and otherwise runs in no-repo mode with git operations disabled",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the help does not say %q:\n%s", want, help.String())
		}
	}
}

// callPositions gives where in the function name of main.go each function or method is first called.
func callPositions(t *testing.T, name string) map[string]token.Pos {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	positions := map[string]token.Pos{}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != name || fn.Recv != nil {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			var called string
			switch fun := call.Fun.(type) {
			case *ast.Ident:
				called = fun.Name
			case *ast.SelectorExpr:
				called = fun.Sel.Name
			}
			if _, seen := positions[called]; called != "" && !seen {
				positions[called] = call.Pos()
			}
			return true
		})
	}
	return positions
}

func checkCallOrder(t *testing.T, function string, positions map[string]token.Pos, first string, then ...string) {
	t.Helper()
	for _, later := range then {
		if !positions[first].IsValid() || !positions[later].IsValid() || positions[first] > positions[later] {
			t.Errorf("%s must call %s before %s", function, first, later)
		}
	}
}

// The folders are checked before nairid asks the backend for anything or writes anything, and the job folders
// are set before jobs are recovered. Setting them writes nothing.
func TestNewCmdRunner_ChecksTheRepoFoldersFirstAndSetsTheirJobFoldersBeforeRecovery(t *testing.T) {
	positions := callPositions(t, "NewCmdRunner")
	checkCallOrder(t, "NewCmdRunner", positions, "homeRepoFlag", "resolveRepositoryContext")
	checkCallOrder(t, "NewCmdRunner", positions, "checkRepoFolders",
		"fetchAndSetToken", "fetchAndApplyEnvVars", "startAgentMCPAndArtifacts", "processAgentRules", "writeMCPConfigs",
		"processSkills", "processPermissions", "resolveRepositoryContext")
	checkCallOrder(t, "NewCmdRunner", positions, "startJobFoldersInRepoFolders", "recoverJobs")
	if positions["RecoverJobs"].IsValid() {
		t.Error("NewCmdRunner recovers jobs itself, not through recoverJobs, which waits for main's checks with several --repo")
	}
}

// Repos 2 to 5 are locked with the home repo, and read on GitHub after the home repo's own checks. Their pre-push
// hooks are written after every check and before nairid changes anything in the home repo. Jobs of a start with
// several --repo are recovered only after all of that.
func TestStart_LocksAndReadsTheOtherReposBeforeAnyChange(t *testing.T) {
	positions := callPositions(t, "main")
	checkCallOrder(t, "main", positions, "lockOtherRepoFolders", "acquireNamespaceLock", "ValidateGitEnvironment")
	checkCallOrder(t, "main", positions, "ValidateGitEnvironment", "checkOtherReposReadable")
	checkCallOrder(t, "main", positions, "checkOtherReposReadable", "guardRepoFolders")
	checkCallOrder(t, "main", positions, "guardRepoFolders",
		"InstallPushGuard", "CleanupOrphanedWorktrees", "CleanupStaleBranches", "CleanupOrphanedJobFolders",
		"startSocketIOClientWithRetry")
	checkCallOrder(t, "main", positions, "InstallPushGuard", "recoverJobs")
	checkCallOrder(t, "main", positions, "recoverJobs",
		"CleanupOrphanedWorktrees", "CleanupStaleBranches", "CleanupOrphanedJobFolders", "startSocketIOClientWithRetry")
}

// A start with no --repo or one recovers its jobs where it always did, in NewCmdRunner. A start with several
// recovers them only once main has locked and checked every folder.
func TestRecoverJobs_WithSeveralRepoFlagsWaitsForMainsChecks(t *testing.T) {
	var recovered []string
	original := recoverJobsAtStart
	recoverJobsAtStart = func(*models.AppState, *usecases.GitUseCase, *handlers.JobDispatcher, *handlers.MessageHandler) {
		recovered = append(recovered, "recovered")
	}
	t.Cleanup(func() { recoverJobsAtStart = original })

	for _, tt := range []struct {
		name    string
		folders []repoFolder
		want    []bool
	}{
		{"no --repo or one", nil, []bool{true, false}},
		{"several --repo", []repoFolder{{flag: "api"}, {flag: "web"}}, []bool{false, true}},
	} {
		cr := &CmdRunner{repoFolders: tt.folders}
		for i, checked := range []bool{false, true} {
			recovered = nil
			cr.recoverJobs(checked)
			if got := len(recovered) == 1; got != tt.want[i] {
				t.Errorf("%s: recoverJobs(%v) recovered %v, want %v", tt.name, checked, got, tt.want[i])
			}
		}
	}
}
