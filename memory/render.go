package memory

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	mainFile = "MEMORY.md"

	maxDescriptionRunes = 120
	maxIndexBytes       = 8 << 10
	maxNotSavedLines    = 20

	sectionHead = "# Memory\n" +
		"Auto-generated from ~/.nairi/memory/. Edit there, not here.\n" +
		"Save or fix lasting facts as you learn them: key ones in MEMORY.md, details in subfolders. No secrets.\n"
)

// renderSection is all the agent is told about its memory: how to use it, MEMORY.md as it is on disk, and the index
// of the other files. notSaved says why Nairi has no copy of a file.
func renderSection(files map[string][]byte, notSaved map[string]string) string {
	main := string(files[mainFile])
	if len(main) > maxMainFileBytes {
		main = strings.ToValidUTF8(main[:maxMainFileBytes], "")
	}
	if main != "" && !strings.HasSuffix(main, "\n") {
		main += "\n"
	}
	return sectionHead + "\n<memory_md>\n" + main + "</memory_md>\n\n<memory_index>\n" +
		renderIndex(files, notSaved) + "</memory_index>"
}

func renderIndex(files map[string][]byte, notSaved map[string]string) string {
	var head strings.Builder
	notSavedPaths := slices.Sorted(maps.Keys(notSaved))
	for i, name := range notSavedPaths {
		if i == maxNotSavedLines {
			fmt.Fprintf(&head, "- %d more files are NOT SAVED\n", len(notSavedPaths)-i)
			break
		}
		fmt.Fprintf(&head, "- %s: NOT SAVED, %s\n", oneLine(name), notSaved[name])
	}

	var full strings.Builder
	inFolder := map[string]int{}
	var inRoot []string
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if name == mainFile || notSaved[name] != "" {
			continue
		}
		line := "- " + oneLine(name)
		if text := description(string(files[name])); text != "" {
			line += ": " + text
		}
		full.WriteString(line + "\n")
		if folder := path.Dir(name); folder != "." {
			inFolder[folder]++
		} else {
			inRoot = append(inRoot, line)
		}
	}
	if head.Len()+full.Len() <= maxIndexBytes {
		return head.String() + full.String()
	}

	lines := make([]string, 0, len(inFolder)+len(inRoot))
	for _, folder := range slices.Sorted(maps.Keys(inFolder)) {
		count := "1 file"
		if inFolder[folder] > 1 {
			count = fmt.Sprintf("%d files", inFolder[folder])
		}
		lines = append(lines, fmt.Sprintf("- %s/: %s", oneLine(folder), count))
	}
	lines = append(lines, inRoot...)
	const room = 32 // for the last line
	for i, line := range lines {
		if head.Len()+len(line)+1 > maxIndexBytes-room {
			fmt.Fprintf(&head, "- and %d more\n", len(lines)-i)
			break
		}
		head.WriteString(line + "\n")
	}
	return head.String()
}

// description is the description in the file's front matter, or else its first heading.
func description(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	body := text
	if rest, ok := strings.CutPrefix(text, "---\n"); ok {
		if front, after, ok := strings.Cut(rest, "\n---"); ok {
			body = after
			if found := frontMatterDescription(front); found != "" {
				return shorten(found)
			}
		}
	}
	inCode := false
	for line := range strings.Lines(body) {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inCode = !inCode
		}
		heading := strings.TrimLeft(line, "#")
		if inCode || heading == line || !strings.HasPrefix(heading, " ") {
			continue
		}
		if heading = oneLine(heading); heading != "" {
			return shorten(heading)
		}
	}
	return ""
}

func frontMatterDescription(front string) string {
	lines := strings.Split(front, "\n")
	for i, line := range lines {
		value, ok := strings.CutPrefix(line, "description:")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		if strings.HasPrefix(value, ">") || strings.HasPrefix(value, "|") {
			value = ""
		}
		// YAML goes on with a value on indented lines.
		for _, next := range lines[i+1:] {
			if !strings.HasPrefix(next, " ") && !strings.HasPrefix(next, "\t") {
				break
			}
			value += " " + strings.TrimSpace(next)
		}
		value = oneLine(value)
		if len(value) > 1 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		return value
	}
	return ""
}

// oneLine keeps text from a file or its name on its own line of the index.
func oneLine(text string) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(text, "?"))
	return strings.Join(strings.Fields(text), " ")
}

func shorten(text string) string {
	if utf8.RuneCountInString(text) <= maxDescriptionRunes {
		return text
	}
	return strings.TrimSpace(string([]rune(text)[:maxDescriptionRunes-1])) + "…"
}
