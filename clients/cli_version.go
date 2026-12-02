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

var cliVersionRe = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)(-\S+)?`)

// CLIVersionProbe runs "<name> --version" the way agent turns run that CLI.
func CLIVersionProbe(name string) func() (string, error) {
	return func() (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		out, err := BuildAgentCommandWithContext(ctx, name, "--version").CombinedOutput()
		return string(out), err
	}
}

// CLIVersionAtLeast reports whether the version the probe prints is at least least (major, minor, patch).
// A pre-release of least counts as older. If the probe fails or prints no version, the answer is no.
func CLIVersionAtLeast(name string, probe func() (string, error), least [3]int) bool {
	out, err := probe()
	if err != nil {
		log.Warn("Could not read the %s version: %v", name, err)
		return false
	}
	m := cliVersionRe.FindStringSubmatch(out)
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
