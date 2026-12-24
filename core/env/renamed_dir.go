package env

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"nairid/core/log"
)

// RenamedDir is a folder of nairid that moves from its old eksecd name to a new one. A link stays at the old name,
// because older versions of nairid, the backend and agents' own prompts still use it.
type RenamedDir struct {
	Old string
	New string
}

// AttachmentsDir holds the files sent to jobs, a folder for each session. Only the attachments folder moves, not
// /tmp/eksecd around it, which holds the locks every version takes: in /tmp itself Linux lets no other user, such
// as the agent's, follow a link.
var AttachmentsDir = RenamedDir{
	Old: filepath.Join("/tmp", legacyConfigDirName, "attachments"),
	New: filepath.Join("/tmp", configDirName, "attachments"),
}

// swapNames is a var so tests can make it fail.
var swapNames = swapNamesOnDisk

// Path is the name the folder has now. It creates nothing.
//
// A real folder at the old name wins over one at the new name: it has not moved yet, and nairid 0.0.90, which wrote
// to ~/.config/nairid for a day, may have left an old copy there.
func (d RenamedDir) Path() string {
	old, err := os.Lstat(d.Old)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if _, err := os.Lstat(d.New); err == nil && !isDir(d.New) {
			return d.Old
		}
		return d.New
	case err == nil && old.Mode().Type() == fs.ModeSymlink && d.oldLeadsToNew():
		return d.New
	}
	// Also a link to a place of the user's own, mounted right now or not.
	return d.Old
}

func (d RenamedDir) oldLeadsToNew() bool {
	oldInfo, oldErr := os.Stat(d.Old)
	newInfo, newErr := os.Stat(d.New)
	if oldErr == nil && newErr == nil {
		return os.SameFile(oldInfo, newInfo)
	}
	return d.isOwnLink(d.Old)
}

// Move gives the folder its new name and leaves a link at the old one. On an error, Path is still where the data is,
// and the next start tries again. inUse says why the folder can't move right now; it is asked only when there is
// a folder to move.
func (d RenamedDir) Move(inUse func() error) error {
	old, err := os.Lstat(d.Old)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return d.makeNew()
	case err != nil:
		return err
	case old.Mode().Type() == fs.ModeSymlink:
		return nil
	case !old.IsDir():
		return fmt.Errorf("%s is not a folder", d.Old)
	}
	if err := inUse(); err != nil {
		return err
	}
	return d.moveOld()
}

// makeNew makes the folder of a new install, or adds the missing link to one that has only the new name.
func (d RenamedDir) makeNew() error {
	if d.Path() != d.New {
		return fmt.Errorf("%s is not a folder", d.New)
	}
	if err := os.MkdirAll(d.New, 0755); err != nil {
		// Path goes by what is there, so a real folder at the old name keeps nairid working.
		return errors.Join(err, os.MkdirAll(d.Old, 0755))
	}
	if err := os.MkdirAll(filepath.Dir(d.Old), 0755); err != nil {
		return err
	}
	target, err := d.linkTarget()
	if err != nil {
		return err
	}
	if err := os.Symlink(target, d.Old); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s has no link at its old name: %w", d.New, err)
	}
	return nil
}

// moveOld puts the link at the new name and then swaps the two names in one step, so at no moment is the old name
// missing. A start that ended before the swap leaves only that link, which leads nowhere, and the next one removes it.
func (d RenamedDir) moveOld() (err error) {
	target, err := d.linkTarget()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(d.New), 0755); err != nil {
		return err
	}
	putBack, err := d.clearNewName()
	if err != nil {
		return err
	}
	if err := os.Symlink(target, d.New); err != nil {
		return errors.Join(err, putBack())
	}
	if err := swapNames(d.Old, d.New); err != nil {
		if d.isOwnLink(d.New) {
			err = errors.Join(err, os.Remove(d.New), putBack())
		}
		return fmt.Errorf("failed to move %s to %s: %w", d.Old, d.New, err)
	}
	log.Info("📁 Moved %s to %s and left a link at the old name", d.Old, d.New)
	return nil
}

// clearNewName frees the new name. What nairid did not put there is renamed, never deleted, and putBack undoes that.
func (d RenamedDir) clearNewName() (putBack func() error, err error) {
	nothing := func() error { return nil }
	there, err := os.Lstat(d.New)
	if errors.Is(err, fs.ErrNotExist) {
		return nothing, nil
	}
	if err != nil {
		return nil, err
	}
	if d.isOwnLink(d.New) {
		return nothing, os.Remove(d.New)
	}
	aside := fmt.Sprintf("%s.set-aside-%d", d.New, time.Now().UnixNano())
	if err := os.Rename(d.New, aside); err != nil {
		return nil, fmt.Errorf("failed to set %s aside: %w", d.New, err)
	}
	putBack = func() error { return os.Rename(aside, d.New) }
	if there.IsDir() {
		// Its state files hold messages, and older versions let every user read them.
		if err := os.Chmod(aside, 0700); err != nil {
			return nil, errors.Join(err, putBack())
		}
	}
	return putBack, nil
}

// linkTarget is relative, so the link also works where the home folder is mounted under another path.
func (d RenamedDir) linkTarget() (string, error) {
	return filepath.Rel(filepath.Dir(d.Old), d.New)
}

// isOwnLink says whether path is a link as nairid makes it. At the new name such a link leads to itself.
func (d RenamedDir) isOwnLink(path string) bool {
	target, err := d.linkTarget()
	if err != nil {
		return false
	}
	link, err := os.Readlink(path)
	return err == nil && link == target
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
