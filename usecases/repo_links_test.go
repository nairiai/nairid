package usecases

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"nairid/clients"
	"nairid/models"
)

func TestTheRepositoryURLForCommitLinksHasNoLogin(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for address, want := range map[string]string{
		"https://github.com/acme/api.git":                        "https://github.com/acme/api",
		"git@github.com:acme/api.git":                            "https://github.com/acme/api",
		"https://x-access-token:FAKE@github.com/acme/api.git":    "https://github.com/acme/api",
		"https://oauth2:FAKE@gitlab.com/group/sub/project.git":   "https://gitlab.com/group/sub/project",
		"https://FAKE@gitlab.com/group/project.git":              "https://gitlab.com/group/project",
		"https://someone:FA@KE@gitlab.example.com/group/project": "https://gitlab.example.com/group/project",
		"ssh://oauth2:FAKE@gitlab.com/group/project.git":         "ssh://gitlab.com/group/project",
	} {
		repo := t.TempDir()
		for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", address}} {
			cmd := exec.Command("git", args...)
			cmd.Dir = repo
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		useCase := NewGitUseCase(clients.NewGitClient(), models.NewAppState("agent", filepath.Join(t.TempDir(), "state.json")))
		if got, err := useCase.RepositoryURL(repo); err != nil || got != want {
			t.Errorf("%s: RepositoryURL = %q, %v, want %q", address, got, err, want)
		}
	}
}
