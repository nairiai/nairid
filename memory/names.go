package memory

import (
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// systemCanHave says whether a file with this name can be on disk. Windows reserves some names and characters, and
// drops a dot or space at the end of a name, so the file would come back under another one.
func systemCanHave(goos, name string) bool {
	if goos != "windows" {
		return true
	}
	if strings.ContainsAny(name, `<>:"|?*`) || !filepath.IsLocal(filepath.FromSlash(name)) {
		return false
	}
	return !slices.ContainsFunc(strings.Split(name, "/"), func(part string) bool {
		return strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ")
	})
}

// caseClashes returns the writes that a system that ignores case would put in another file, or in another folder than
// the one named. What is on disk keeps its name, and then the first name in order does.
func caseClashes(now *localFiles, deletes []string, writes map[string][]byte) []string {
	names := map[string]string{} // by the name in the form the system compares
	claim := func(name string) (clash bool) {
		forms := map[string]string{}
		for ; name != "."; name = path.Dir(name) {
			form := cases.Fold().String(norm.NFD.String(name)) // macOS ignores how accents are written too
			if other, taken := names[form]; taken && other != name {
				return true
			}
			forms[form] = name
		}
		maps.Copy(names, forms)
		return false
	}
	for _, onDisk := range []map[string]string{now.hashes, now.notSaved} {
		for name := range onDisk {
			if !slices.Contains(deletes, name) {
				claim(name)
			}
		}
	}
	for name := range now.folders {
		claim(name)
	}
	var clashes []string
	for _, name := range slices.Sorted(maps.Keys(writes)) {
		if claim(name) {
			clashes = append(clashes, name)
		}
	}
	return clashes
}
