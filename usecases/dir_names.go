package usecases

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"nairid/clients"
	"nairid/utils"
)

// dirNames are the two names of a folder in the agent's home that holds job work. Nothing moves from the old one to
// the new one: git and running jobs have the absolute paths. New work goes to the new one, what is in the old one is
// used and cleaned up there.
type dirNames struct {
	old string
	new string
}

// The two sit next to each other, never one in the other: the clean-up of the worktrees deletes every folder that
// has no .git, and a job folder has none.
var (
	worktreeDirNames  = dirNames{old: ".eksec_worktrees", new: ".nairi_worktrees"}
	jobFolderDirNames = dirNames{old: ".eksec_jobs", new: ".nairi_jobs"}
)

func (n dirNames) all() []string {
	return []string{n.new, n.old}
}

// inUse is the name new work goes under, and the other one. The old name stays in use where the user mounted a volume
// or put a link: the new one could be on a disk that does not outlive a restart. It also stays when the new one is
// a link: that could lead to another agent's folder, and the clean-ups delete what no job of this agent has.
func (n dirNames) inUse(home, namespace string) (inUse, other string) {
	for _, folder := range []string{filepath.Join(home, n.new), filepath.Join(home, n.new, namespace)} {
		info, err := os.Lstat(folder)
		if err == nil && !info.IsDir() {
			return n.old, n.new
		}
	}
	parent := home
	for _, folder := range []string{filepath.Join(home, n.old), filepath.Join(home, n.old, namespace)} {
		info, err := os.Lstat(folder)
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		if err != nil || !info.IsDir() || utils.IsOwnMount(parent, folder) {
			return n.old, n.new
		}
		parent = folder
	}
	return n.new, n.old
}

// agentHome is the home the job work goes in: the agent user's in managed mode, where it is on the mounted volume.
func agentHome() (string, error) {
	if execUser := clients.AgentExecUser(); execUser != "" {
		return filepath.Join(agentHomesDir, execUser), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to get home directory: %w", err)
	}
	return home, nil
}
