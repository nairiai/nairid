package utils

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// maxMemoryReadBytes caps the text one read of the memory folder holds. Memory itself is at most 5 MB.
const maxMemoryReadBytes = 32 << 20

// MemoryFolder is what a read of the memory folder found, by slash path in it.
type MemoryFolder struct {
	Exists bool
	Files  map[string][]byte
	// Folders are the folders in it, empty ones too. They are not listed for a hosted agent.
	Folders map[string]bool
	// Large are files over the size asked for, or past maxMemoryReadBytes, so their text was not read.
	Large map[string]bool
	// Skipped are links and other things that are no regular file. They are never followed.
	Skipped map[string]bool
}

func newMemoryFolder() *MemoryFolder {
	return &MemoryFolder{
		Files: map[string][]byte{}, Folders: map[string]bool{}, Large: map[string]bool{}, Skipped: map[string]bool{},
	}
}

// MemoryDir is the agent's memory folder in the home of the user the agent runs as.
func MemoryDir(targetHomeDir string) (string, error) {
	homeDir, err := resolveHomeDir(targetHomeDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(homeDir, ".nairi", "memory"), nil
}

var errMemoryDirNotAFolder = errors.New("the memory folder is a link or not a folder")

// ReadMemoryFolder reads dir, where files over maxFileBytes are only named. An error never means that files are
// gone. A running agent can move files during the read, so it is tried three times.
func ReadMemoryFolder(ctx context.Context, dir string, maxFileBytes int64) (*MemoryFolder, error) {
	for try := 1; ; try++ {
		folder, err := readMemoryFolder(ctx, dir, maxFileBytes)
		if err == nil {
			return folder, nil
		}
		if try == 3 || ctx.Err() != nil || errors.Is(err, errMemoryDirNotAFolder) {
			return nil, fmt.Errorf("failed to read the memory folder: %w", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func readMemoryFolder(ctx context.Context, dir string, maxFileBytes int64) (*MemoryFolder, error) {
	if execUser, asAgent := agentUserOwning(dir); asAgent {
		return readMemoryFolderAs(ctx, execUser, dir, maxFileBytes)
	}
	folder := newMemoryFolder()
	for _, d := range []string{filepath.Dir(dir), dir} {
		info, err := os.Lstat(d)
		if errors.Is(err, fs.ErrNotExist) {
			return folder, nil
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, errMemoryDirNotAFolder
		}
	}
	folder.Exists = true
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	var read int64
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name != "." {
				folder.Folders[name] = true
			}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !entry.Type().IsRegular() {
			folder.Skipped[name] = true
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Size() > maxFileBytes || read+info.Size() > maxMemoryReadBytes {
			folder.Large[name] = true
			return nil
		}
		content, err := root.ReadFile(filepath.FromSlash(name))
		if err != nil {
			return err
		}
		read += int64(len(content))
		folder.Files[name] = content
		return nil
	})
	if err != nil {
		return nil, err
	}
	return folder, nil
}

// readMemoryScript prints the names of the files over $2 bytes, then those of links and the like, each ended by a
// zero byte and each list by one more, and then a tar of the other files. tar stores a link as a link.
const readMemoryScript = `set -e -o pipefail
export COPYFILE_DISABLE=1
if [ -L "$1" ] || [ -L "${1%/*}" ]; then exit 90; fi
if [ ! -e "$1" ]; then exit 91; fi
if [ ! -d "$1" ]; then exit 90; fi
cd -P -- "$1"
find . -type f -size +"$2"c -print0; printf '\0'
find . ! -type f ! -type d -print0; printf '\0'
find . -type f ! -size +"$2"c -print0 | tar --null -c -f - -T -`

func readMemoryFolderAs(ctx context.Context, execUser, dir string, maxFileBytes int64) (*MemoryFolder, error) {
	cmd := runAsUserContext(
		ctx,
		execUser,
		"bash",
		"-c",
		readMemoryScript,
		"bash",
		dir,
		strconv.FormatInt(maxFileBytes, 10),
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	folder, readErr := parseMemoryListing(bufio.NewReader(stdout), maxFileBytes)
	_, _ = io.Copy(io.Discard, stdout)
	if err := cmd.Wait(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 91 {
			return newMemoryFolder(), nil
		}
		if errors.As(err, &exit) && exit.ExitCode() == 90 {
			return nil, errMemoryDirNotAFolder
		}
		return nil, fmt.Errorf("as user %s: %w (stderr: %s)", execUser, err, strings.TrimSpace(stderr.String()))
	}
	if readErr != nil {
		return nil, readErr
	}
	folder.Exists = true
	return folder, nil
}

func parseMemoryListing(r *bufio.Reader, maxFileBytes int64) (*MemoryFolder, error) {
	folder := newMemoryFolder()
	for _, names := range []map[string]bool{folder.Large, folder.Skipped} {
		for {
			name, err := r.ReadString(0)
			if err != nil {
				return nil, fmt.Errorf("the file list is cut short: %w", err)
			}
			if name == "\x00" {
				break
			}
			names[path.Clean(strings.TrimSuffix(name, "\x00"))] = true
		}
	}
	archive := tar.NewReader(r)
	var read int64
	for {
		header, err := archive.Next()
		if err == io.EOF {
			return folder, nil
		}
		if err != nil {
			return nil, err
		}
		name := path.Clean(header.Name)
		switch {
		case header.Typeflag == tar.TypeLink:
			// A second name of a file already in the tar.
			original, ok := folder.Files[path.Clean(header.Linkname)]
			if !ok {
				folder.Large[name] = true
				continue
			}
			folder.Files[name] = original
		case header.Typeflag != tar.TypeReg:
			folder.Skipped[name] = true
		case header.Size > maxFileBytes || read+header.Size > maxMemoryReadBytes:
			folder.Large[name] = true
		default:
			content, err := io.ReadAll(archive)
			if err != nil {
				return nil, err
			}
			read += int64(len(content))
			folder.Files[name] = content
		}
	}
}

// MemoryChange is what to change in the memory folder, by slash path in it.
type MemoryChange struct {
	Deletes []string
	Writes  map[string][]byte
	// Before is the text of the files as last read. A file that is different now, or new, is left as it is. nil
	// skips the check.
	Before map[string][]byte
}

// ChangeMemoryFolder makes dir if it is missing, removes the files in Deletes with the folders that leaves empty,
// and then writes the files in Writes. A path this system can't have in dir is left out, with an error. A link is
// never followed, so nothing outside dir changes. What is in the way stays, and the file is not written: a folder
// at its path, or a file or link where it needs a folder.
func ChangeMemoryFolder(ctx context.Context, dir string, change MemoryChange) error {
	var failed []error
	unusable := func(name string) bool {
		if name != "." && fs.ValidPath(name) && filepath.IsLocal(filepath.FromSlash(name)) {
			return false
		}
		failed = append(failed, fmt.Errorf("%q is not a path in the memory folder", name))
		return true
	}
	deletes := slices.DeleteFunc(slices.Clone(change.Deletes), unusable)
	paths := slices.DeleteFunc(slices.Sorted(maps.Keys(change.Writes)), unusable)
	if execUser, asAgent := agentUserOwning(dir); asAgent {
		return errors.Join(append(failed, changeMemoryFolderAs(ctx, execUser, dir, deletes, paths, change))...)
	}

	// Opened one level up: a file is written beside the memory folder and then moved in, so the agent never
	// reads half a file and an interrupted write leaves nothing that would be uploaded.
	parent, name := filepath.Dir(dir), filepath.Base(dir)
	if info, err := os.Lstat(parent); err == nil && !info.IsDir() {
		return errMemoryDirNotAFolder
	}
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(parent)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if info, err := root.Lstat(name); err == nil && !info.IsDir() {
		return errMemoryDirNotAFolder
	}
	if err := root.MkdirAll(name, 0o755); err != nil {
		return err
	}
	asBefore := func(file string) bool {
		if change.Before == nil {
			return true
		}
		before, existed := change.Before[file]
		path := filepath.Join(name, filepath.FromSlash(file))
		info, err := root.Lstat(path)
		if err != nil || info.IsDir() {
			return !existed // a folder in the way is dealt with at the write
		}
		if !existed || !info.Mode().IsRegular() || info.Size() != int64(len(before)) {
			return false
		}
		now, err := root.ReadFile(path)
		return err == nil && bytes.Equal(now, before)
	}
	for _, file := range deletes {
		if asBefore(file) {
			failed = append(failed, removeMemoryFile(root, name, filepath.FromSlash(file)))
		}
	}
	for _, file := range paths {
		failed = append(failed, writeMemoryFile(root, name, filepath.FromSlash(file), change.Writes[file],
			func() bool { return asBefore(file) }))
	}
	return errors.Join(failed...)
}

func removeMemoryFile(root *os.Root, dir, file string) error {
	for parent := filepath.Dir(file); parent != "."; parent = filepath.Dir(parent) {
		if info, err := root.Lstat(filepath.Join(dir, parent)); err != nil || !info.IsDir() {
			return nil
		}
	}
	info, err := root.Lstat(filepath.Join(dir, file))
	if err != nil || info.IsDir() {
		return nil
	}
	if err := root.Remove(filepath.Join(dir, file)); err != nil {
		return err
	}
	for parent := filepath.Dir(file); parent != "."; parent = filepath.Dir(parent) {
		if root.Remove(filepath.Join(dir, parent)) != nil {
			break // not empty
		}
	}
	return nil
}

func writeMemoryFile(root *os.Root, dir, file string, content []byte, asBefore func() bool) error {
	folder := dir
	if parent := filepath.Dir(file); parent != "." {
		for _, part := range strings.Split(parent, string(filepath.Separator)) {
			folder = filepath.Join(folder, part)
			info, err := root.Lstat(folder)
			if err == nil && info.IsDir() {
				continue
			}
			if err == nil {
				return fmt.Errorf("%s is in the way of a folder", folder)
			}
			if err := root.Mkdir(folder, 0o755); err != nil {
				return err
			}
		}
	}
	temp := fmt.Sprintf(".memory-%d-%d", os.Getpid(), time.Now().UnixNano())
	defer func() { _ = root.Remove(temp) }()
	if err := root.WriteFile(temp, content, 0o644); err != nil {
		return err
	}
	target := filepath.Join(dir, file)
	if !asBefore() {
		return nil
	}
	if info, err := root.Lstat(target); err == nil && info.IsDir() {
		if err := root.Remove(target); err != nil { // an empty folder is no loss
			return err
		}
	}
	return root.Rename(temp, target)
}

// changeMemoryScript is ChangeMemoryFolder for sudo: $1 is the folder, $2 is "check" to leave files that are not as
// before, $3 how many of the paths after it are deletes. The tar on stdin has the other paths in new/, and those that
// were there before in old/.
const changeMemoryScript = `umask 002
dir=$1; check=$2; deletes=$3; shift 3
if [ -L "$dir" ] || [ -L "${dir%/*}" ]; then echo "$dir is a link" >&2; exit 90; fi
mkdir -p -- "$dir" || exit 1
tmp=$(mktemp -d "${dir%/*}/.memory.XXXXXX") || exit 1
trap 'rm -rf -- "$tmp"' EXIT
tar -x -p -f - -C "$tmp" || exit 1
cd -P -- "$dir" || exit 1
failed=0
in_real_folder() {
  local rest=$1 parent=
  while [[ $rest == */* ]]; do
    parent=$parent${rest%%/*}; rest=${rest#*/}
    if [ -L "./$parent" ] || [ ! -d "./$parent" ]; then
      [ "$2" = make ] || return 1
      mkdir -- "./$parent" || return 1
    fi
    parent=$parent/
  done
}
as_before() {
  [ "$check" = check ] || return 0
  if [ -L "./$1" ]; then return 1; fi
  if [ -f "$tmp/old/$1" ]; then [ -f "./$1" ] && cmp -s -- "$tmp/old/$1" "./$1"; return; fi
  [ ! -e "./$1" ] || [ -d "./$1" ]
}
for path in "${@:1:deletes}"; do
  in_real_folder "$path" look || continue
  if [ -d "./$path" ] && [ ! -L "./$path" ]; then continue; fi
  as_before "$path" || continue
  rm -f -- "./$path" || { failed=1; continue; }
  while [[ $path == */* ]]; do path=${path%/*}; rmdir -- "./$path" 2>/dev/null || break; done
done
for path in "${@:deletes+1}"; do
  if ! in_real_folder "$path" make; then failed=1; continue; fi
  as_before "$path" || continue
  if [ -L "./$path" ]; then rm -f -- "./$path"; fi
  if [ -d "./$path" ] && ! rmdir -- "./$path"; then echo "$path is a folder" >&2; failed=1; continue; fi
  mv -f -- "$tmp/new/$path" "./$path" || failed=1
done
exit $failed`

func changeMemoryFolderAs(
	ctx context.Context, execUser, dir string, deletes, paths []string, change MemoryChange,
) error {
	var archive bytes.Buffer
	w := tar.NewWriter(&archive)
	files := map[string][]byte{}
	for _, name := range paths {
		files["new/"+name] = change.Writes[name]
	}
	for _, name := range slices.Concat(deletes, paths) {
		if before, ok := change.Before[name]; ok {
			files["old/"+name] = before
		}
	}
	for name, content := range files {
		header := &tar.Header{
			Typeflag: tar.TypeReg, Name: name, Mode: 0o664, Size: int64(len(content)), ModTime: time.Now(),
		}
		if err := w.WriteHeader(header); err != nil {
			return err
		}
		if _, err := w.Write(content); err != nil {
			return err
		}
	}
	if err := w.Close(); err != nil {
		return err
	}
	check := "check"
	if change.Before == nil {
		check = "force"
	}
	args := slices.Concat(
		[]string{"bash", "-c", changeMemoryScript, "bash", dir, check, strconv.Itoa(len(deletes))}, deletes, paths,
	)
	cmd := runAsUserContext(ctx, execUser, args...)
	cmd.Stdin = &archive
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to change the memory folder as user %s: %w (%s)",
			execUser, err, strings.TrimSpace(string(output)))
	}
	return nil
}

// RemoveMemoryFolder removes dir and all in it. A folder that is gone is fine.
func RemoveMemoryFolder(dir string) error {
	return removeAllAsTargetUser(dir)
}

// checkMemoryDir gives an error when dir, or the folder it is in, is a link or no folder. Then all of it is the
// user's, and nothing there may be changed. Missing ones are fine.
func checkMemoryDir(ctx context.Context, dir string) error {
	execUser, asAgent := agentUserOwning(dir)
	for _, d := range []string{filepath.Dir(dir), dir} {
		if asAgent {
			const script = `if [ -L "$1" ] || { [ -e "$1" ] && [ ! -d "$1" ]; }; then exit 90; fi`
			err := runAsUserContext(ctx, execUser, "bash", "-c", script, "bash", d).Run()
			var exit *exec.ExitError
			if errors.As(err, &exit) && exit.ExitCode() == 90 {
				return errMemoryDirNotAFolder
			}
			if err != nil {
				return fmt.Errorf("failed to check %s as user %s: %w", d, execUser, err)
			}
			continue
		}
		info, err := os.Lstat(d)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return errMemoryDirNotAFolder
		}
	}
	return nil
}

// SetMemoryFolderAside renames dir and returns the new path, or "" when there is no dir.
func SetMemoryFolderAside(ctx context.Context, dir string) (string, error) {
	if err := checkMemoryDir(ctx, dir); err != nil {
		return "", err
	}
	aside := fmt.Sprintf("%s-before-%s", dir, time.Now().UTC().Format("20060102-150405.000000000"))
	if execUser, asAgent := agentUserOwning(dir); asAgent {
		const script = `if [ ! -e "$1" ]; then exit 91; fi; mv -- "$1" "$2"`
		output, err := runAsUserContext(ctx, execUser, "bash", "-c", script, "bash", dir, aside).CombinedOutput()
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 91 {
			return "", nil
		}
		if err != nil {
			return "", fmt.Errorf(
				"failed to move the memory folder aside: %w (%s)",
				err,
				strings.TrimSpace(string(output)),
			)
		}
		return aside, nil
	}
	err := os.Rename(dir, aside)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return aside, err
}

func memoryOwnerPath(dir string) string { return dir + ".owner" }

// ReadMemoryOwner returns the id of the agent that dir is in use for, or "" when it is free.
func ReadMemoryOwner(dir string) (string, error) {
	content, err := readFileAsTargetUser(memoryOwnerPath(dir))
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("failed to read whose memory folder it is: %w", err)
	}
	return strings.TrimSpace(string(content)), nil
}

// ClaimMemoryFolder notes that dir is in use for agentID. The caller has made sure that no other agent has it.
func ClaimMemoryFolder(ctx context.Context, dir, agentID string) error {
	if err := checkMemoryDir(ctx, dir); err != nil {
		return err
	}
	file := memoryOwnerPath(dir)
	if err := mkdirAllAsTargetUser(filepath.Dir(file)); err != nil {
		return fmt.Errorf("failed to create %s: %w", filepath.Dir(file), err)
	}
	if err := replaceFileAsTargetUser(file, []byte(agentID+"\n"), 0o644); err != nil {
		return fmt.Errorf("failed to claim the memory folder: %w", err)
	}
	return nil
}

// ReleaseMemoryFolder frees dir for another agent.
func ReleaseMemoryFolder(dir string) error {
	return removeAllAsTargetUser(memoryOwnerPath(dir))
}

func runAsUserContext(ctx context.Context, user string, args ...string) *exec.Cmd {
	command := runAsUser(user, args...).Args
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	cmd.WaitDelay = 2 * time.Second
	return cmd
}
