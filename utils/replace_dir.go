package utils

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"nairid/core/log"
)

// replaceDirScript empties $2, creates it and the other dirs given, and extracts the tar on stdin
// into $2. When $1 is best-effort, a failed rm doesn't stop it: rm's errors go to stdout, apart
// from tar's, and the files land over what's left. -p keeps each file's mode, which sudo's umask
// 022 would otherwise mask. The tar holds files only: tar sets a dir entry's mode exactly,
// dropping the setgid bit the agent's home passes down, while the dirs it creates for a file's
// parents follow umask 002 and keep it, as mkdirAllAsTargetUser's do.
const replaceDirScript = `removal=$1; shift
umask 002
rm -rf "$1" 2>&1 || [ "$removal" = best-effort ] || exit
mkdir -p "$@" && tar -x -p -f - -C "$1"`

// dirWriter fills the directory replaceDirAsTargetUser emptied. Paths are absolute, inside it.
type dirWriter struct {
	root  string
	tar   *tar.Writer // nil writes directly
	files int
	now   time.Time
}

// replaceDirAsTargetUser empties dir, creates it and subdirs, and lets fill write the files. In the
// agent user's home all of it goes through one sudo call, files as a tar stream, where a sudo per
// file cost about 65 ms each. Elsewhere it writes directly. what names the content in the log,
// e.g. "3 skill(s)". A failure to empty dir is fatal when removeFailed is nil; otherwise
// removeFailed gets it and the files are written over what's left.
func replaceDirAsTargetUser(dir string, subdirs []string, what string, removeFailed func(error), fill func(w *dirWriter) error) error {
	start := time.Now()
	w := &dirWriter{root: filepath.Clean(dir), now: start}
	for _, subdir := range subdirs {
		if _, err := w.rel(subdir); err != nil {
			return err
		}
	}

	execUser, asAgent := agentUserOwning(dir)
	if !asAgent {
		if err := os.RemoveAll(dir); err != nil {
			if removeFailed == nil {
				return fmt.Errorf("failed to empty %s: %w", dir, err)
			}
			removeFailed(err)
		}
		for _, d := range append([]string{dir}, subdirs...) {
			if err := os.MkdirAll(d, 0755); err != nil {
				return fmt.Errorf("failed to create %s: %w", d, err)
			}
		}
		if err := fill(w); err != nil {
			return err
		}
		log.Info("📦 Deployed %s, %d file(s) to %s in %d ms", what, w.files, dir, time.Since(start).Milliseconds())
		return nil
	}

	removal := "strict"
	if removeFailed != nil {
		removal = "best-effort"
	}
	args := append([]string{"sh", "-c", replaceDirScript, "sh", removal, dir}, subdirs...)
	cmd := runAsUser(execUser, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("failed to deploy to %s as user %s: %w", dir, execUser, err)
	}
	var rmErrors, stderr bytes.Buffer
	cmd.Stdout = &rmErrors
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to deploy to %s as user %s: %w", dir, execUser, err)
	}
	w.tar = tar.NewWriter(stdin)
	fillErr := fill(w)
	// A write that fails here because tar died shows up below, with tar's stderr.
	_ = w.tar.Close()
	_ = stdin.Close()
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("failed to deploy to %s as user %s: %w (stderr: %s)", dir, execUser, err, strings.TrimSpace(rmErrors.String()+stderr.String()))
	}
	if rmErrors.Len() > 0 {
		removeFailed(errors.New(strings.TrimSpace(rmErrors.String())))
	}
	if fillErr != nil {
		return fillErr
	}
	log.Info("📦 Deployed %s, %d file(s) to %s as %s in %d ms", what, w.files, dir, execUser, time.Since(start).Milliseconds())
	return nil
}

func (w *dirWriter) writeFile(filePath string, content []byte, perm os.FileMode) error {
	rel, err := w.rel(filePath)
	if err != nil {
		return err
	}
	if w.tar == nil {
		if err := os.MkdirAll(filepath.Dir(filePath), 0755); err != nil {
			return err
		}
		if err := os.WriteFile(filePath, content, perm); err != nil {
			return err
		}
		w.files++
		return nil
	}

	header := &tar.Header{Typeflag: tar.TypeReg, Name: rel, Mode: int64(perm), Size: int64(len(content)), ModTime: w.now}
	if err := w.tar.WriteHeader(header); err != nil {
		return err
	}
	if _, err := w.tar.Write(content); err != nil {
		return err
	}
	w.files++
	return nil
}

func (w *dirWriter) rel(p string) (string, error) {
	rel, err := filepath.Rel(w.root, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s is outside %s", p, w.root)
	}
	return filepath.ToSlash(rel), nil
}
