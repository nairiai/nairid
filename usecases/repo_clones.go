package usecases

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"nairid/clients"
	"nairid/core/log"
	"nairid/utils"
)

// agentHomesDir holds the agent user's home. A var so tests can stand in for /home.
var agentHomesDir = "/home"

// maxCloneFailures is how many failed clones of a repo in a row are tried before nairid waits for its restart.
const maxCloneFailures = 3

// cloneRetryWaits is how long after its first and second failure a clone waits before the next try. A held job
// asks for a pass every few seconds, and three tries in a row would all meet the same passing fault.
var cloneRetryWaits = [maxCloneFailures - 1]time.Duration{time.Minute, 5 * time.Minute}

// ExtraRepoClones keeps a clone of each of a hosted agent's repos 2 to 5 next to its home clone, in
// <home>/repos/<owner>/<repo>, where the hosted image clones the home repo. Job folders are made from them. It
// never deletes, changes or uses a folder it did not clone, and never touches the home clone.
type ExtraRepoClones struct {
	ownerDir        string
	repos           []RepoName // the home repo first
	diskUsedPercent func(path string) (int, error)

	now        func() time.Time
	passAsked  atomic.Bool    // a background pass is asked for and has not started
	background sync.WaitGroup // the background passes, for tests

	mu        sync.Mutex // one pass at a time; guards the fields below
	done      map[string]bool
	usable    map[string]bool      // the clone nairid makes is in the repo's folder
	failures  map[string]int       // failed clones in a row
	nextTry   map[string]time.Time // no clone before then, after a failure
	listedOut bool
}

// ClonesState says whether job folders can be made from the clones.
type ClonesState int

const (
	ClonesBeingMade ClonesState = iota
	ClonesReady
	// ClonesNotMade: a repo's folder is not a clone nairid can use, or its clone failed too often. Not
	// tried again before nairid restarts.
	ClonesNotMade
)

// NewExtraRepoClones returns nil for an agent with one repo, with no git call and no log line. For two or more
// repos it returns nil, with one log line, when nairid may not clone: with no agent user to clone as, or with a
// home clone that is not where the hosted image puts it.
func NewExtraRepoClones(homeClone string, repos []RepoName) *ExtraRepoClones {
	if len(repos) < 2 {
		return nil
	}
	execUser := clients.AgentExecUser()
	if execUser == "" {
		log.Info("📦 Not cloning this agent's other %d repos: nairid clones only as the agent user, and none is set",
			len(repos)-1)
		return nil
	}
	if err := CheckAgentRepos(repos); err != nil {
		log.Warn("⚠️ Not cloning this agent's other repos: %v", err)
		return nil
	}
	home := repos[0]
	ownerDir := filepath.Join(agentHomesDir, execUser, "repos", home.Owner())
	if filepath.Clean(homeClone) != filepath.Join(ownerDir, home.Repo()) {
		log.Warn("⚠️ Not cloning this agent's other repos: its home clone is not in %s", ownerDir)
		return nil
	}
	for _, repo := range repos[1:] {
		if repo.Owner() != home.Owner() {
			log.Warn("⚠️ Not cloning this agent's other repos: one has another owner than %s", home.Owner())
			return nil
		}
	}
	return &ExtraRepoClones{
		ownerDir:        ownerDir,
		repos:           repos,
		diskUsedPercent: utils.DiskUsedPercent,
		now:             time.Now,
		done:            make(map[string]bool),
		usable:          make(map[string]bool),
		failures:        make(map[string]int),
		nextTry:         make(map[string]time.Time),
	}
}

// ClonePath is the folder of repo's clone.
func (c *ExtraRepoClones) ClonePath(repo RepoName) string {
	return filepath.Join(c.ownerDir, repo.Repo())
}

// AgentRepos lists the agent's repos with their clones, the home repo first.
func (c *ExtraRepoClones) AgentRepos(homeClone string) []AgentRepo {
	repos := []AgentRepo{{Name: c.repos[0], ClonePath: homeClone}}
	for _, repo := range c.repos[1:] {
		repos = append(repos, AgentRepo{Name: repo, ClonePath: c.ClonePath(repo)})
	}
	return repos
}

// State says whether every clone is there to use. It never waits: while a pass runs the clones are being made.
func (c *ExtraRepoClones) State() ClonesState {
	if !c.mu.TryLock() {
		return ClonesBeingMade
	}
	defer c.mu.Unlock()
	state := ClonesReady
	for _, repo := range c.repos[1:] {
		switch {
		case c.usable[repo.String()]:
		case c.done[repo.String()] || c.failures[repo.String()] >= maxCloneFailures:
			return ClonesNotMade
		default:
			state = ClonesBeingMade
		}
	}
	return state
}

// TryInBackground makes the missing clones in a background pass, after the one running. It never waits. A pass
// asked for and not started yet is not asked for twice: it covers this call too.
func (c *ExtraRepoClones) TryInBackground() {
	if !c.passAsked.CompareAndSwap(false, true) {
		return
	}
	c.background.Add(1)
	go func() {
		defer c.background.Done()
		c.mu.Lock()
		defer c.mu.Unlock()
		c.passAsked.Store(false)
		c.makeMissing()
	}()
}

// MakeMissing makes the missing clones, one at a time, after a pass that is running.
func (c *ExtraRepoClones) MakeMissing() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.makeMissing()
}

func (c *ExtraRepoClones) makeMissing() {
	if resolved, err := filepath.EvalSymlinks(c.ownerDir); err != nil || resolved != c.ownerDir {
		c.logOnce(c.ownerDir, "⚠️ Not cloning this agent's other repos: %s is not a plain folder", c.ownerDir)
		return
	}
	for _, repo := range c.repos[1:] {
		if !c.done[repo.String()] && c.failures[repo.String()] < maxCloneFailures &&
			!c.now().Before(c.nextTry[repo.String()]) {
			c.makeClone(repo)
		}
	}
	c.logFoldersNotListed()
}

// makeClone clones repo unless its folder is there. A folder that is not the clone nairid makes is kept as it
// is and the repo is skipped. A clone that is held back is tried again at the next pass, and one that fails at
// the first pass after its wait, up to maxCloneFailures failures in a row. A clone left half-made is removed
// first, also on a full disk.
func (c *ExtraRepoClones) makeClone(repo RepoName) {
	path := c.ClonePath(repo)
	address := "https://github.com/" + repo.Owner() + "/" + repo.Repo() + ".git"
	info, err := os.Lstat(path)
	if err == nil {
		c.done[repo.String()] = true
		if why := notTheClone(path, info, address); why != nil {
			log.Warn("⚠️ Not cloning %s: %s %v. nairid neither deletes nor uses it", repo, path, why)
			return
		}
		c.usable[repo.String()] = true
		log.Info("📦 %s has its clone, %s", repo, path)
		return
	}
	if !errors.Is(err, fs.ErrNotExist) {
		log.Warn("⚠️ Not cloning %s now, %s could not be looked at: %v", repo, path, err)
		return
	}
	tempName := cloneTempName(repo)
	if _, err := os.Lstat(filepath.Join(c.ownerDir, tempName)); err == nil {
		if err := clients.RemoveCloneLeftover(c.ownerDir, tempName); err != nil {
			log.Warn("⚠️ Not cloning %s now, its half-made clone could not be removed: %v", repo, err)
			return
		}
		log.Info("📦 Removed a half-made clone of %s", repo)
	}
	if c.diskAlmostFull(repo) {
		return
	}
	err = clients.CloneRepoAsAgentUser(c.ownerDir, tempName, repo.Repo(), address, utils.DiskAlmostFullPercent)
	if err != nil {
		failures := c.failures[repo.String()] + 1
		c.failures[repo.String()] = failures
		if failures >= maxCloneFailures {
			log.Warn("⚠️ Failed to clone %s %d times in a row, it is tried again only after nairid restarts: %v",
				repo, maxCloneFailures, err)
			return
		}
		wait := cloneRetryWaits[failures-1]
		c.nextTry[repo.String()] = c.now().Add(wait)
		log.Warn("⚠️ Failed to clone %s, it is tried again at the next job after %s: %v", repo, wait, err)
		return
	}
	c.done[repo.String()] = true
	c.usable[repo.String()] = true
	log.Info("📦 Cloned %s into %s", repo, path)
}

// notTheClone says why the folder at path is not the clone of address that nairid makes, or nil when it is. A
// clone of the same repo saved with a login in its address, as the hosted image saves the home repo's, is made
// the clone nairid makes: the repo can have been the agent's home repo before. When that fails, the reason holds
// why.
func notTheClone(path string, info fs.FileInfo, address string) error {
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		return errors.New("is a link")
	case !info.IsDir():
		return errors.New("is not a folder")
	}
	notAClone := "is not a clone with the address " + address
	isClone, err := clients.IsCloneOf(path, address)
	switch {
	case err != nil:
		return errors.New(notAClone)
	case isClone:
		return nil
	}
	taken, err := clients.TakeCloneSavedWithALogin(path, address)
	if err != nil {
		return fmt.Errorf("%s, and it could not be taken as one: %w", notAClone, err)
	}
	if !taken {
		return errors.New(notAClone)
	}
	log.Info("📦 %s had a login in its address, as the home repo's clone has. It now has the address %s, "+
		"and git takes the login as in the clones nairid makes", path, address)
	return nil
}

// cloneTempName is where a clone is made before it gets its folder. A '+' is in no repo's name.
func cloneTempName(repo RepoName) string {
	return "." + repo.Repo() + "+nairid-clone"
}

// diskAlmostFull holds back a clone from 95% full. A disk that cannot be read holds nothing back.
func (c *ExtraRepoClones) diskAlmostFull(repo RepoName) bool {
	usedPercent, err := c.diskUsedPercent(c.ownerDir)
	if err != nil {
		log.Warn("⚠️ Cloning %s as usual, the disk check failed: %v", repo, err)
		return false
	}
	if usedPercent < utils.DiskAlmostFullPercent {
		return false
	}
	log.Warn("⚠️ Not cloning %s now: the disk is %d%% full. It is tried again at the next job", repo, usedPercent)
	return true
}

// logFoldersNotListed says once how many folders next to the clones are not repos of this agent now, such as
// the clone of a repo taken off it. nairid deletes none of them. Their names are not logged: the agent can
// name a folder.
func (c *ExtraRepoClones) logFoldersNotListed() {
	if c.listedOut {
		return
	}
	c.listedOut = true
	folders, err := clients.ListRepoFolders(c.ownerDir)
	if err != nil {
		log.Warn("⚠️ Could not list the folders next to this agent's clones: %v", err)
		return
	}
	notListed := 0
	for _, folder := range folders {
		if checkRepoNamePart(folder, maxRepoNameLength) != nil {
			continue
		}
		listed := false
		for _, repo := range c.repos {
			listed = listed || strings.EqualFold(folder, repo.Repo())
		}
		if !listed {
			notListed++
		}
	}
	if notListed > 0 {
		log.Info("📦 %d folders in %s are not repos of this agent now. nairid deletes none of them",
			notListed, c.ownerDir)
	}
}

func (c *ExtraRepoClones) logOnce(key, format string, args ...any) {
	if c.done[key] {
		return
	}
	c.done[key] = true
	log.Warn(format, args...)
}
