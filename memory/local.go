package memory

import (
	"bytes"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"nairid/clients"
	"nairid/utils"
)

// The backend's limits. It refuses files over them, so they are not sent.
const (
	maxMainFileBytes = 32 << 10
	maxFileBytes     = 256 << 10
	maxFiles         = 200
	maxTotalBytes    = 5 << 20
	maxPathBytes     = 255
)

// markerFile is in the memory folder and holds syncState.Token. It is not part of the memory.
const markerFile = ".nairid-sync"

const (
	tooLargeReason = "over the size limit, make it smaller"
	notTextReason  = "not a text file"
	badPathReason  = "its path is not allowed"
	invalidReason  = "its path is not allowed, or clashes with another file or folder"
	noRoomReason   = "memory is full, remove or merge files"
	linkReason     = "links are not saved"
)

// localFiles is a read of the memory folder, sorted into what can be uploaded and what can't.
type localFiles struct {
	exists   bool
	marker   string // the token in the marker file
	folders  map[string]bool
	files    map[string][]byte // all files that could be read, for the Memory section
	hashes   map[string]string
	notSaved map[string]string // why a file can't be uploaded; it stays on disk as it is
}

func sortLocalFiles(folder *utils.MemoryFolder, state *syncState) *localFiles {
	local := &localFiles{
		exists: folder.Exists, folders: folder.Folders, files: map[string][]byte{}, hashes: map[string]string{}, notSaved: map[string]string{},
	}
	local.marker = string(folder.Files[markerFile])
	for name := range folder.Skipped {
		local.notSaved[name] = linkReason
	}
	for name := range folder.Large {
		local.notSaved[name] = tooLargeReason
	}
	delete(local.notSaved, markerFile)
	for name, content := range folder.Files {
		if name == markerFile || path.Base(name) == ".DS_Store" {
			continue
		}
		local.files[name] = content
		local.hashes[name] = hashOf(content)
		switch {
		case !allowedPath(name):
			local.notSaved[name] = badPathReason
		case len(content) > maxFileBytes, name == mainFile && len(content) > maxMainFileBytes:
			local.notSaved[name] = tooLargeReason
		case !utf8.Valid(content), bytes.IndexByte(content, 0) >= 0:
			local.notSaved[name] = notTextReason
		}
	}
	local.leaveOutWhatDoesNotFit(state)
	return local
}

// leaveOutWhatDoesNotFit gives the room to unchanged files first, then changed ones, then new ones.
func (l *localFiles) leaveOutWhatDoesNotFit(state *syncState) {
	rank := func(name string) int {
		known, ok := state.Files[name]
		switch {
		case ok && known.Hash == l.hashes[name]:
			return 0
		case ok || name == mainFile:
			return 1
		}
		return 2
	}
	names := slices.Sorted(maps.Keys(l.files))
	slices.SortStableFunc(names, func(a, b string) int { return rank(a) - rank(b) })
	count, total := 0, 0
	for _, name := range names {
		if l.notSaved[name] != "" {
			continue
		}
		size := len(l.files[name])
		if rank(name) > 0 && (count >= maxFiles || total+size > maxTotalBytes) {
			l.notSaved[name] = noRoomReason
			continue
		}
		count++
		total += size
	}
}

// allowedPath is also the check on paths from the backend, so a download stays in the folder.
func allowedPath(name string) bool {
	badRune := strings.ContainsFunc(name, func(r rune) bool { return r == '\\' || unicode.IsControl(r) })
	first, _, _ := strings.Cut(name, "/")
	return name != "." && len(name) <= maxPathBytes && fs.ValidPath(name) && !badRune &&
		path.Base(name) != ".DS_Store" && !strings.EqualFold(first, markerFile)
}

// blocked says a file is on disk in a form that can't be uploaded, or behind a link, so it does not count as deleted.
func (l *localFiles) blocked(name string) bool {
	for ; name != "."; name = path.Dir(name) {
		if l.notSaved[name] != "" {
			return true
		}
	}
	return false
}

func (l *localFiles) has(name string) bool {
	return l.hashes[name] != "" || l.blocked(name)
}

// describedBy says that this is the folder that state is about, and all that is different was done to it since.
func (l *localFiles) describedBy(state *syncState) bool {
	return state.Token != "" && l.marker == state.Token
}

// inTheWay says that text that never reached Nairi is where one of the files goes.
func (l *localFiles) inTheWay(state *syncState, files []clients.AgentMemoryFile) bool {
	theirs := map[string]string{}
	for _, file := range files {
		if allowedPath(file.Path) {
			theirs[file.Path] = ""
			if !file.Deleted {
				theirs[file.Path] = hashOf([]byte(file.Content))
			}
		}
	}
	clash := func(name string) bool {
		for other := range theirs {
			if other == name || strings.HasPrefix(other, name+"/") || strings.HasPrefix(name, other+"/") {
				return true
			}
		}
		return false
	}
	for name := range l.notSaved {
		if clash(name) {
			return true
		}
	}
	for name, hash := range l.hashes {
		if hash != state.Files[name].Hash && hash != theirs[name] && clash(name) {
			return true
		}
	}
	return false
}

// changes are the deletes and then the writes that bring Nairi up to the folder. Files the backend refused go along
// with other changes, which may have made room for them, but not on their own.
func (l *localFiles) changes(state *syncState) []clients.AgentMemoryChange {
	var changes, refused []clients.AgentMemoryChange
	for _, name := range slices.Sorted(maps.Keys(state.Files)) {
		if _, ok := l.files[name]; !ok && !l.blocked(name) {
			changes = append(changes, clients.AgentMemoryChange{
				Op: clients.AgentMemoryDelete, Path: name, BaseRevision: state.Files[name].Revision,
			})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(l.files)) {
		known := state.Files[name]
		if l.notSaved[name] != "" || known.Hash == l.hashes[name] {
			continue
		}
		content := string(l.files[name])
		change := clients.AgentMemoryChange{
			Op: clients.AgentMemoryWrite, Path: name, BaseRevision: known.Revision, Content: &content,
		}
		if state.Refused[name].Hash == l.hashes[name] {
			refused = append(refused, change)
			continue
		}
		changes = append(changes, change)
	}
	if len(changes) == 0 {
		return nil
	}
	return append(changes, refused...)
}
