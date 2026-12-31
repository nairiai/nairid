package memory

import (
	"fmt"
	"strings"
	"testing"
)

func TestDescription(t *testing.T) {
	for name, tt := range map[string]struct{ text, want string }{
		"front matter":        {"---\ntitle: x\ndescription: \"How to deploy\"\n---\n# Heading\n", "How to deploy"},
		"folded front matter": {"---\ndescription: >\n  How to\n  deploy\n---\n", "How to deploy"},
		"windows line ends":   {"---\r\ndescription: How\r\n---\r\n", "How"},
		"first heading":       {"text\n\n## How to deploy\n# Other\n", "How to deploy"},
		"no description":      {"---\ntitle: x\n---\n# Heading\n", "Heading"},
		"not in code":         {"```sh\n# a comment\n```\n# Heading\n", "Heading"},
		"nothing":             {"#tag\nplain text\n", ""},
		"long":                {"# " + strings.Repeat("é", 200), strings.Repeat("é", maxDescriptionRunes-1) + "…"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := description(tt.text); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestLongIndexShowsFolders(t *testing.T) {
	files := map[string][]byte{"MEMORY.md": nil, "root.md": []byte("# Root")}
	for i := range 150 {
		files[fmt.Sprintf("customers/%03d.md", i)] = []byte("# " + strings.Repeat("d", 100))
	}
	files["runbooks/a.md"] = nil
	want := "- customers/: 150 files\n- runbooks/: 1 file\n- root.md: Root\n"
	if got := renderIndex(files, nil); got != want {
		t.Fatalf("got:\n%s", got)
	}
	for i := range 199 {
		files[fmt.Sprintf("%s%03d/a.md", strings.Repeat("f", 100), i)] = nil
	}
	if got := renderIndex(files, nil); len(got) > maxIndexBytes || !strings.HasSuffix(got, " more\n") {
		t.Fatalf("%d bytes, ends with %q", len(got), got[len(got)-40:])
	}
}
