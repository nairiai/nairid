package clients

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"

	"nairid/core/log"
)

// RepoKind tells a repo on GitLab apart from a repo on any other host, which nairid treats as it treated every
// host before: as GitHub.
type RepoKind int

const (
	RepoKindOther RepoKind = iota
	RepoKindGitLab
)

func (k RepoKind) String() string {
	if k == RepoKindGitLab {
		return "GitLab"
	}
	return "not GitLab"
}

// RepoAddress is where a repo lives, read from the address of its origin: its kind, the host its web pages are
// on, in lower case, and the full path of the project, at any depth, as in gitlab.com and group/sub/project. The
// host holds a port only when a web address names one other than its scheme's own. The zero value is an address
// that could not be read, of RepoKindOther.
type RepoAddress struct {
	Kind RepoKind
	Host string
	Path string
}

// String is host/path, as in gitlab.com/group/sub/project.
func (a RepoAddress) String() string {
	if a.Host == "" {
		return ""
	}
	return a.Host + "/" + a.Path
}

const publicGitLabHost = "gitlab.com"

// gitLabHostSetting is the host NAIRI_GITLAB_HOST names, "" when it names none.
var gitLabHostSetting atomic.Value

// SetGitLabHost takes the value of NAIRI_GITLAB_HOST, a company's own GitLab server: one bare host name, as in
// gitlab.example.com, or "" for gitlab.com only. Any other value is refused, and the error does not repeat it.
// Call it once at start, before any address is read.
func SetGitLabHost(value string) error {
	if why := refusedGitLabHost(value); why != "" {
		return fmt.Errorf("NAIRI_GITLAB_HOST is refused: %s. Give one bare host name, as in gitlab.example.com", why)
	}
	gitLabHostSetting.Store(strings.ToLower(value))
	if value != "" {
		log.Info("🦊 A repo on %s is a GitLab repo (NAIRI_GITLAB_HOST)", strings.ToLower(value))
	}
	return nil
}

func refusedGitLabHost(value string) string {
	switch {
	case value == "":
		return ""
	case strings.Contains(value, "://"):
		return "it has a scheme, such as https://"
	case strings.ContainsAny(value, " ,;\t\r\n"):
		return "it names more than one host, or holds a space"
	case strings.Contains(value, "@"):
		return "it holds a login"
	case strings.Contains(value, "/"):
		return "it has a path"
	case strings.Contains(value, ":"):
		return "it has a port"
	case !isHostName(strings.ToLower(value)):
		return "it is not a host name"
	case strings.EqualFold(value, "github.com"):
		return "github.com is not a GitLab server"
	}
	return ""
}

// KindOfHost is RepoKindGitLab for gitlab.com and for the host NAIRI_GITLAB_HOST names, exactly, in any case.
func KindOfHost(host string) RepoKind {
	host = strings.ToLower(host)
	if setting, _ := gitLabHostSetting.Load().(string); host == publicGitLabHost || (setting != "" && host == setting) {
		return RepoKindGitLab
	}
	return RepoKindOther
}

// Limits of an address the reader reads. GitLab nests a project at most 20 groups deep. host/path names the
// folder of the agent's saved state when it names the agent, so it stays well below a file name's 255 bytes.
const (
	maxRepoPathParts       = 21
	maxRepoAddressNameSize = 200
)

// ReadRepoAddress reads the address of a repo's origin: a web address (https:// or http://), an SSH address
// (ssh://), or git's short SSH form, user@host:path. A login in it is left out, and so are a .git and a slash at
// the end. It gives false for an address it cannot read for sure, so that repo stays of RepoKindOther: one with a
// space, a star, a '?' or a '#' (where git ends the host), a '[' or a ']' (git reads a host between brackets), a
// line break or another character that is not plain ASCII anywhere; an SSH address, of either form, with a '%'
// (git decodes an ssh:// address before it finds the host); a path part that is empty, only dots, starts with '-'
// or holds other than letters, digits, '.', '_' and '-'; a path of one part or of more than 21; or a host/path
// longer than 200 characters.
func ReadRepoAddress(address string) (RepoAddress, bool) {
	if strings.IndexFunc(address, isOddInAddress) >= 0 {
		return RepoAddress{}, false
	}
	host, path, ok := splitRepoAddress(address)
	if name, _, _ := strings.Cut(host, ":"); !ok || !isHostName(name) {
		return RepoAddress{}, false
	}
	path = strings.TrimSuffix(strings.TrimSuffix(path, "/"), ".git")
	if !isRepoPath(path) || len(host)+1+len(path) > maxRepoAddressNameSize {
		return RepoAddress{}, false
	}
	return RepoAddress{Kind: KindOfHost(host), Host: host, Path: path}, true
}

func isOddInAddress(r rune) bool {
	return r <= ' ' || r >= 0x7f || r == '*' || r == '\\' || r == '?' || r == '#' || r == '[' || r == ']'
}

// splitRepoAddress gives the host, in lower case, and the path of address. The host keeps the port of a web
// address, unless it is the scheme's own. An SSH port is not where the web pages are, so it is left out.
func splitRepoAddress(address string) (host, path string, ok bool) {
	scheme, rest, found := strings.Cut(address, "://")
	if !found {
		return splitShortSSHAddress(address)
	}
	authority, path, _ := strings.Cut(rest, "/")
	login, hostAndPort, _ := cutLogin(authority)
	if strings.HasPrefix(login, "-") {
		return "", "", false
	}
	name, port, hasPort := strings.Cut(strings.ToLower(hostAndPort), ":")
	if hasPort && !isPort(port) {
		return "", "", false
	}
	switch strings.ToLower(scheme) {
	case "https":
		return withWebPort(name, port, "443"), path, true
	case "http":
		return withWebPort(name, port, "80"), path, true
	case "ssh":
		if strings.Contains(address, "%") {
			return "", "", false
		}
		return name, path, true
	}
	return "", "", false
}

// splitShortSSHAddress reads user@host:path. The user is needed: without it, the address could be a folder.
func splitShortSSHAddress(address string) (host, path string, ok bool) {
	userAndHost, path, found := strings.Cut(address, ":")
	user, host, hasUser := cutLogin(userAndHost)
	if !found || !hasUser || user == "" || strings.HasPrefix(user, "-") || strings.Contains(userAndHost, "/") ||
		strings.Contains(address, "%") {
		return "", "", false
	}
	return strings.ToLower(host), path, true
}

// cutLogin splits an address's authority at its last '@'.
func cutLogin(authority string) (login, host string, found bool) {
	at := strings.LastIndex(authority, "@")
	if at < 0 {
		return "", authority, false
	}
	return authority[:at], authority[at+1:], true
}

func withWebPort(name, port, schemesPort string) string {
	if port == "" || port == schemesPort {
		return name
	}
	return name + ":" + port
}

func isPort(port string) bool {
	number, err := strconv.Atoi(port)
	return err == nil && number > 0 && number <= 65535 && strconv.Itoa(number) == port
}

// isHostName says whether name is a host name in lower case: labels of letters, digits and '-', joined by
// dots, none empty and none starting or ending with '-'.
func isHostName(name string) bool {
	if name == "" || len(name) > 253 {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' ||
			strings.ContainsFunc(label, func(r rune) bool { return !isHostNameCharacter(r) }) {
			return false
		}
	}
	return true
}

func isRepoPath(path string) bool {
	parts := strings.Split(path, "/")
	if len(parts) < 2 || len(parts) > maxRepoPathParts {
		return false
	}
	for _, part := range parts {
		if part == "" || strings.Trim(part, ".") == "" || part[0] == '-' ||
			strings.ContainsFunc(part, func(r rune) bool { return !isRepoPathCharacter(r) }) ||
			strings.HasSuffix(strings.ToLower(part), ".git") {
			return false
		}
	}
	return true
}

func isHostNameCharacter(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-'
}

func isRepoPathCharacter(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-'
}

// errOriginNotRead is an origin whose address could not be read.
var errOriginNotRead = errors.New("the address of origin cannot be read")

// OriginAddress reads where the repo's origin is. Read it once, at start, and keep it: the agent can change the
// repo's git settings later. An address that cannot be read gives the zero RepoAddress and an error.
func (g *GitClient) OriginAddress() (RepoAddress, error) {
	address, err := g.getRawRemoteURL()
	if err != nil {
		return RepoAddress{}, err
	}
	read, ok := ReadRepoAddress(address)
	if !ok {
		return RepoAddress{}, errOriginNotRead
	}
	return read, nil
}
