package usecases

import (
	"errors"
	"fmt"
	"strings"
)

// MaxAgentRepos is how many repos one agent may have.
const MaxAgentRepos = 5

// GitHub's own limits for the name of an owner and of a repo.
const (
	maxRepoOwnerLength = 39
	maxRepoNameLength  = 100
	maxJobIDLength     = 128
)

// RepoName is a GitHub repo, as in acme/api. Only ParseRepoName makes one, so no folder or address is ever
// built from a name that did not pass the check.
type RepoName struct {
	owner string
	repo  string
}

func (n RepoName) Owner() string { return n.owner }

func (n RepoName) Repo() string { return n.repo }

func (n RepoName) String() string { return n.owner + "/" + n.repo }

// ParseRepoName is the one name check for both sources of a repo: the remote of a --repo folder and the
// backend's list. Both name it github.com/acme/api, the remote maybe with .git at the end.
func ParseRepoName(identifier string) (RepoName, error) {
	host, path, _ := strings.Cut(strings.TrimSuffix(identifier, ".git"), "/")
	owner, repo, found := strings.Cut(path, "/")
	if !strings.EqualFold(host, "github.com") || !found {
		return RepoName{}, fmt.Errorf("%s is not a GitHub repo named as github.com/owner/repo", shownName(identifier))
	}
	if err := checkRepoNamePart(owner, maxRepoOwnerLength); err != nil {
		return RepoName{}, fmt.Errorf("the owner in %s %w", shownName(identifier), err)
	}
	if err := checkRepoNamePart(repo, maxRepoNameLength); err != nil {
		return RepoName{}, fmt.Errorf("the repo name in %s %w", shownName(identifier), err)
	}
	return RepoName{owner: owner, repo: repo}, nil
}

func checkRepoNamePart(part string, maxLength int) error {
	switch {
	case part == "":
		return errors.New("is empty")
	case strings.IndexFunc(part, notAllowedInRepoName) >= 0:
		return errors.New("may hold only the letters a to z and A to Z, digits, '.', '_' and '-'")
	case len(part) > maxLength:
		return fmt.Errorf("is longer than %d characters", maxLength)
	case part == "." || part == ".." || strings.EqualFold(part, ".git"):
		return errors.New("may not be '.', '..' or '.git'")
	case part[0] == '-':
		return errors.New("may not start with '-'")
	case strings.HasSuffix(part, "."):
		return errors.New("may not end with '.', which Windows drops")
	case strings.HasSuffix(strings.ToLower(part), ".git"):
		return errors.New("may not end with '.git'")
	case isWindowsDeviceName(part):
		return errors.New("is a name Windows keeps for a device")
	}
	return nil
}

func notAllowedInRepoName(r rune) bool {
	return !isASCIILetterOrDigit(r) && r != '.' && r != '_' && r != '-'
}

func isASCIILetterOrDigit(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

// isWindowsDeviceName: Windows opens the device for such a name, also with an extension, as in nul.txt.
func isWindowsDeviceName(name string) bool {
	base, _, _ := strings.Cut(strings.ToUpper(name), ".")
	switch base {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	return len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) &&
		base[3] >= '0' && base[3] <= '9'
}

// shownName shows a name from outside only when it holds nothing that could be a login or a mention.
func shownName(name string) string {
	if name == "" || strings.IndexFunc(name, func(r rune) bool { return notAllowedInRepoName(r) && r != '/' }) >= 0 {
		return "a name with characters that are not allowed"
	}
	return fmt.Sprintf("%q", name)
}

// CheckAgentRepos refuses a list of repos that would share a folder: on a Mac or on Windows, names that
// differ only in upper and lower case are one folder.
func CheckAgentRepos(names []RepoName) error {
	if len(names) == 0 || len(names) > MaxAgentRepos {
		return fmt.Errorf("an agent has 1 to %d repos, not %d", MaxAgentRepos, len(names))
	}
	ownerSpelling := make(map[string]string, len(names))
	folders := make(map[string]bool, len(names))
	for _, name := range names {
		if name.owner == "" || name.repo == "" {
			return errors.New("a repo name did not go through the name check")
		}
		owner := strings.ToLower(name.owner)
		if spelling, seen := ownerSpelling[owner]; seen && spelling != name.owner {
			return fmt.Errorf("the owner %q is also spelled %q: on a Mac both are one folder", spelling, name.owner)
		}
		ownerSpelling[owner] = name.owner
		folder := strings.ToLower(name.String())
		if folders[folder] {
			return fmt.Errorf("%s is in the list twice, maybe in other upper and lower case", name)
		}
		folders[folder] = true
	}
	return nil
}

// checkJobFolderName checks a job id from the backend, as in job_01JE5..., before it names a folder.
func checkJobFolderName(jobID string) error {
	if jobID == "" || len(jobID) > maxJobIDLength || jobID[0] == '-' || isWindowsDeviceName(jobID) ||
		strings.IndexFunc(jobID, func(r rune) bool { return !isASCIILetterOrDigit(r) && r != '_' && r != '-' }) >= 0 {
		return fmt.Errorf("a job id may hold only letters, digits, '_' and '-', up to %d, so %s cannot name a folder",
			maxJobIDLength, shownName(jobID))
	}
	return nil
}
