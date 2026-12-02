package clients

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"nairid/core/log"
)

// The line each tool prints for --version, such as "codex-cli 0.149.0" and "2.1.334 (Claude Code)".
var (
	CodexVersionLine      = regexp.MustCompile(`(?m)^codex-cli (\d+)\.(\d+)\.(\d+)(-\S+)?`)
	ClaudeCodeVersionLine = regexp.MustCompile(`(?m)^(\d+)\.(\d+)\.(\d+)(-\S+)? \(Claude Code\)`)
)

var cliVersionTimeout = 30 * time.Second

// CLIVersionProbe runs "<name> --version" the way agent turns run that CLI, and returns what it prints on stdout.
// A stopped turn does not cut it short, so a stop never leaves the version unknown for the rest of the process.
func CLIVersionProbe(name string) func(ctx context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cliVersionTimeout)
		defer cancel()
		out, err := BuildAgentCommandWithContext(ctx, name, "--version").Output()
		return string(out), err
	}
}

// CLIVersionAtLeast reports whether the probe prints versionLine with a version of at least least (major, minor,
// patch). A pre-release of least counts as older. If the probe fails or prints no such line, the answer is no.
func CLIVersionAtLeast(ctx context.Context, name string, probe func(context.Context) (string, error), versionLine *regexp.Regexp, least [3]int) bool {
	out, err := probe(ctx)
	if err != nil {
		log.Warn("Could not read the %s version: %v", name, err)
		return false
	}
	m := versionLine.FindStringSubmatch(out)
	if m == nil {
		log.Warn("Could not read the %s version from %q", name, strings.TrimSpace(out))
		return false
	}
	var version [3]int
	for i := range version {
		if version[i], err = strconv.Atoi(m[i+1]); err != nil {
			log.Warn("Could not read the %s version from %q", name, strings.TrimSpace(out))
			return false
		}
	}
	if c := slices.Compare(version[:], least[:]); c != 0 {
		return c > 0
	}
	return m[4] == ""
}
