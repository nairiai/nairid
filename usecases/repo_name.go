package usecases

import (
	"errors"
	"fmt"
	"strings"

	"nairid/clients"
	"nairid/models"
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

// Address is where the repo lives, as kept from the start: every RepoName is on github.com.
func (n RepoName) Address() clients.RepoAddress {
	return clients.RepoAddress{Kind: clients.KindOfHost("github.com"), Host: "github.com", Path: n.String()}
}

// JobRepoAddress is where a repo of a job laid out in a job folder lives: the Address of its name, as in acme/api.
// A name that does not pass the check gives the zero RepoAddress, of RepoKindOther.
func JobRepoAddress(repo models.JobRepo) clients.RepoAddress {
	name, err := ParseRepoName("github.com/" + repo.Repo)
	if err != nil {
		return clients.RepoAddress{}
	}
	return name.Address()
}

// ParseRepoName is the one name check for both sources of a repo: the remote of a --repo folder and the
// backend's list. Both name it github.com/acme/api, the remote maybe with .git at the end. An error says which
// rule failed, never the name: a token pasted in its place must not reach a log.
func ParseRepoName(identifier string) (RepoName, error) {
	name, err := parseRepoName(identifier)
	if err != nil {
		return RepoName{}, fmt.Errorf("the repo %w", err)
	}
	return name, nil
}

// ParseAgentRepos is ParseRepoName for all the repos of an agent, home first, then CheckAgentRepos. An error
// gives the place of the repo in the list.
func ParseAgentRepos(identifiers []string) ([]RepoName, error) {
	if err := checkRepoCount(len(identifiers)); err != nil {
		return nil, err
	}
	names := make([]RepoName, 0, len(identifiers))
	for i, identifier := range identifiers {
		name, err := parseRepoName(identifier)
		if err != nil {
			return nil, fmt.Errorf("the %s repo %w", ordinals[i], err)
		}
		names = append(names, name)
	}
	return names, CheckAgentRepos(names)
}

var ordinals = [MaxAgentRepos]string{"first", "second", "third", "fourth", "fifth"}

func parseRepoName(identifier string) (RepoName, error) {
	host, path, _ := strings.Cut(strings.TrimSuffix(identifier, ".git"), "/")
	owner, repo, found := strings.Cut(path, "/")
	if !strings.EqualFold(host, "github.com") || !found {
		return RepoName{}, errors.New("is not named as github.com/owner/repo")
	}
	if err := checkRepoNamePart(owner, maxRepoOwnerLength); err != nil {
		return RepoName{}, fmt.Errorf("has an owner that %w", err)
	}
	if err := checkRepoNamePart(repo, maxRepoNameLength); err != nil {
		return RepoName{}, fmt.Errorf("has a name that %w", err)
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

// CheckAgentRepos refuses a list of repos that would share a folder: on a Mac or on Windows, names that
// differ only in upper and lower case are one folder.
func CheckAgentRepos(names []RepoName) error {
	if err := checkRepoCount(len(names)); err != nil {
		return err
	}
	ownerPlace := make(map[string]int, len(names))
	folderPlace := make(map[string]int, len(names))
	for i, name := range names {
		if name.owner == "" || name.repo == "" {
			return fmt.Errorf("the %s repo did not go through the name check", ordinals[i])
		}
		owner := strings.ToLower(name.owner)
		if first, seen := ownerPlace[owner]; !seen {
			ownerPlace[owner] = i
		} else if names[first].owner != name.owner {
			return fmt.Errorf("the %s and the %s repo spell one owner in two ways: on a Mac both are one folder",
				ordinals[first], ordinals[i])
		}
		folder := strings.ToLower(name.String())
		if first, seen := folderPlace[folder]; seen {
			return fmt.Errorf("the %s and the %s repo are one repo, maybe in other upper and lower case", ordinals[first], ordinals[i])
		}
		folderPlace[folder] = i
	}
	return nil
}

func checkRepoCount(count int) error {
	if count == 0 || count > MaxAgentRepos {
		return fmt.Errorf("an agent has 1 to %d repos, not %d", MaxAgentRepos, count)
	}
	return nil
}

// checkJobFolderName checks a job id from the backend, as in job_01JE5..., before it names a folder.
func checkJobFolderName(jobID string) error {
	if jobID == "" || len(jobID) > maxJobIDLength || jobID[0] == '-' || isWindowsDeviceName(jobID) ||
		strings.IndexFunc(jobID, func(r rune) bool { return !isASCIILetterOrDigit(r) && r != '_' && r != '-' }) >= 0 {
		return fmt.Errorf("a job id may hold only letters, digits, '_' and '-', up to %d, so this one cannot name a folder",
			maxJobIDLength)
	}
	return nil
}
