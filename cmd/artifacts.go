package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"nairid/clients"
	"nairid/core"
	"nairid/core/log"
	"nairid/utils"
)

// An artifact request that fails in a way that can pass (no answer, a timeout, a 429 or a 5xx) is tried up
// to artifactRetryAttempts times. The waits double from artifactRetryFirstWait with jitter, 30 to 60 s in
// all. A longer Retry-After replaces a wait, and the retries stop rather than wait past artifactRetryBudget.
const (
	artifactRetryAttempts  = 5
	artifactRetryFirstWait = 4 * time.Second
	artifactRetryBudget    = 60 * time.Second
)

// Swapped out in tests.
var (
	artifactRetrySleep  = time.Sleep
	artifactRetryJitter = equalJitter
	// artifactsRetryInterval is how often a start that kept the last download tries again.
	artifactsRetryInterval = time.Minute
	artifactsRetryWait     = waitUnlessDone
	renameArtifactPath     = os.Rename
)

// equalJitter is a wait between half of d and d, so agents one failure hit together don't retry together.
func equalJitter(d time.Duration) time.Duration {
	half := d / 2
	return half + rand.N(d-half+1)
}

// waitUnlessDone waits d and reports whether ctx is still live.
func waitUnlessDone(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// isTransientArtifactError is a failure that can pass: a request that got no answer, or a 429 or 5xx.
func isTransientArtifactError(err error) bool {
	if errors.Is(err, clients.ErrRequestFailed) {
		return true
	}
	var statusErr *clients.StatusError
	return errors.As(err, &statusErr) && statusErr.Transient()
}

// retryArtifactRequest runs fn until it succeeds, fails in a way that can't pass, or the retries run out.
func retryArtifactRequest(what string, fn func() error) error {
	var waited time.Duration
	wait := artifactRetryFirstWait
	for attempt := 1; ; attempt++ {
		err := fn()
		if err == nil || !isTransientArtifactError(err) || attempt == artifactRetryAttempts {
			return err
		}
		next := artifactRetryJitter(wait)
		var statusErr *clients.StatusError
		if errors.As(err, &statusErr) && statusErr.RetryAfter > next {
			next = statusErr.RetryAfter
		}
		if waited+next > artifactRetryBudget {
			return err
		}
		log.Warn("📦 %s failed, retrying in %s (attempt %d of %d): %v",
			what, next.Round(time.Millisecond), attempt+1, artifactRetryAttempts, err)
		artifactRetrySleep(next)
		waited += next
		wait *= 2
	}
}

// artifactsSetup says who asks for the artifacts and how MCP configs are asked for and filtered: with the
// nairid version, what shapes the downloaded files besides the backend's list.
func artifactsSetup(agentsApiClient *clients.AgentsApiClient, mcpSetup agentMCPSetup) string {
	return fmt.Sprintf("%s gateway=%t stdio_only=%t",
		agentsApiClient.Identity(), agentsApiClient.UsesAgentMCPGateway(), mcpSetup.stdioOnly)
}

type stagedArtifact struct {
	location string
	path     string
}

// artifactsDownload is the backend's artifacts, each written to a private staging folder as it arrives,
// so one at a time is held in memory and a failed download leaves the artifact folders as they were.
type artifactsDownload struct {
	setup     string
	etag      string
	unchanged bool   // the backend confirmed the last full download, whose files stay
	dir       string // the staging folder, removed once stored or failed
	files     []stagedArtifact
}

// downloadArtifacts fetches the artifact list and every file in it, retrying failures that can pass.
func downloadArtifacts(
	agentsApiClient *clients.AgentsApiClient, mcpSetup agentMCPSetup,
) (*artifactsDownload, error) {
	log.Info("📦 Fetching agent artifacts from API...")

	setup := artifactsSetup(agentsApiClient, mcpSetup)
	response, err := fetchArtifactList(agentsApiClient, setup)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch artifacts: %w", err)
	}
	download := &artifactsDownload{setup: setup, etag: response.ETag, unchanged: response.NotModified}
	if response.NotModified {
		log.Info("📦 Agent artifacts unchanged since the last download (ETag %s), keeping their files", response.ETag)
		return download, nil
	}
	// Even with no artifacts: store sets the folders it replaces aside in it.
	if download.dir, err = newArtifactsStagingDir(); err != nil {
		return nil, err
	}
	if len(response.Artifacts) == 0 {
		log.Info("📦 No artifacts configured for this agent")
		return download, nil
	}

	log.Info("📦 Found %d artifact(s) to download", len(response.Artifacts))
	for _, artifact := range response.Artifacts {
		log.Info("📦 Processing %s artifact: %s (%s)", artifact.Type, artifact.Title, artifact.Description)
		if err := download.downloadArtifactFiles(agentsApiClient, artifact.Files, mcpSetup.stdioOnly); err != nil {
			download.discard()
			return nil, err
		}
	}
	return download, nil
}

// fetchArtifactList asks with the recorded ETag only while the files still match it: a turn can edit
// them while a retry waits, and a 304 would keep the edits.
func fetchArtifactList(agentsApiClient *clients.AgentsApiClient, setup string) (*clients.ArtifactsResponse, error) {
	var response *clients.ArtifactsResponse
	err := retryArtifactRequest("Fetching the artifact list", func() error {
		ifNoneMatch := utils.ArtifactsETag(core.GetVersion(), setup)
		var err error
		response, err = agentsApiClient.FetchArtifacts(ifNoneMatch)
		if err == nil && response.NotModified && utils.ArtifactsETag(core.GetVersion(), setup) != ifNoneMatch {
			response, err = agentsApiClient.FetchArtifacts("")
		}
		return err
	})
	return response, err
}

// newArtifactsStagingDir sits beside the artifact folders, so a file moves into place without a copy.
func newArtifactsStagingDir() (string, error) {
	rulesDir, err := utils.GetEksecdRulesDir()
	if err != nil {
		return "", err
	}
	parent := filepath.Dir(rulesDir)
	if err := os.MkdirAll(parent, 0755); err != nil {
		return "", fmt.Errorf("failed to create %s: %w", parent, err)
	}
	dir, err := os.MkdirTemp(parent, ".artifacts-download-")
	if err != nil {
		return "", fmt.Errorf("failed to create a staging folder for the artifacts: %w", err)
	}
	return dir, nil
}

func (d *artifactsDownload) downloadArtifactFiles(
	agentsApiClient *clients.AgentsApiClient, files []clients.ArtifactFile, stdioOnly bool,
) error {
	for _, file := range files {
		log.Info("📥 Downloading artifact file to: %s", file.Location)
		content, err := downloadArtifactFile(agentsApiClient, file, stdioOnly)
		if err != nil {
			return fmt.Errorf("failed to download artifact file %s: %w", file.Location, err)
		}
		staged := filepath.Join(d.dir, strconv.Itoa(len(d.files)))
		if err := os.WriteFile(staged, content, 0644); err != nil {
			return fmt.Errorf("failed to stage artifact file %s: %w", file.Location, err)
		}
		d.files = append(d.files, stagedArtifact{location: file.Location, path: staged})
	}
	return nil
}

func downloadArtifactFile(
	agentsApiClient *clients.AgentsApiClient, file clients.ArtifactFile, stdioOnly bool,
) ([]byte, error) {
	var content []byte
	err := retryArtifactRequest("Downloading "+file.Location, func() error {
		var err error
		content, err = utils.FetchArtifact(agentsApiClient, file.AttachmentID, file.Location, stdioOnly)
		return err
	})
	return content, err
}

// discard removes the staging folder and whatever store did not move out of it.
func (d *artifactsDownload) discard() {
	if d.dir == "" {
		return
	}
	if err := os.RemoveAll(d.dir); err != nil {
		log.Warn("📦 Failed to remove the artifacts' staging folder %s: %v", d.dir, err)
	}
}

// store moves the download into the artifact folders, in place of what they held, and records it. If a
// file fails to move, the folders and record it replaced come back.
func (d *artifactsDownload) store() error {
	if d.unchanged {
		return nil
	}
	replaced, err := d.setAside()
	if err != nil {
		return d.rollBack(replaced, err)
	}
	locations, err := d.install()
	if err != nil {
		return d.rollBack(replaced, err)
	}
	d.discard()
	log.Info("✅ Successfully downloaded all artifacts")

	// Failing to record costs only the skip of an unchanged download, or the copy to keep after a failed one.
	if err := utils.RememberArtifactsETag(core.GetVersion(), d.setup, d.etag, locations); err != nil {
		log.Warn("📦 Failed to record the artifacts' download, the next start downloads them again: %v", err)
	}
	return nil
}

// replacedArtifact is a path a download replaces whole, and where it waits meanwhile, if it existed.
type replacedArtifact struct {
	path  string
	aside string
}

// setAside moves the record and the artifact folders into the staging folder. The record goes first,
// so a store that stops halfway never lets a later start skip or keep a download. On failure it returns
// what it already set aside.
func (d *artifactsDownload) setAside() ([]replacedArtifact, error) {
	var replaced []replacedArtifact
	for i, pathOf := range []func() (string, error){
		utils.ArtifactsETagPath, utils.GetEksecdRulesDir, utils.GetEksecdMCPDir, utils.GetEksecdSkillsDir,
	} {
		path, err := pathOf()
		if err != nil {
			return replaced, err
		}
		item := replacedArtifact{path: path, aside: filepath.Join(d.dir, "replaced-"+strconv.Itoa(i))}
		err = renameArtifactPath(path, item.aside)
		if errors.Is(err, os.ErrNotExist) {
			item.aside = ""
			err = nil
		}
		if err != nil {
			return replaced, fmt.Errorf("failed to set aside %s: %w", path, err)
		}
		replaced = append(replaced, item)
	}
	return replaced, nil
}

// rollBack puts back what a failed store set aside. Anything that can't go back stays in the staging
// folder, which is kept and named in the error, so the last intact download is never deleted.
func (d *artifactsDownload) rollBack(replaced []replacedArtifact, err error) error {
	if restoreErr := restoreArtifacts(replaced); restoreErr != nil {
		return fmt.Errorf("%w; putting back the last download failed, recover it from %s: %w", err, d.dir, restoreErr)
	}
	d.discard()
	return err
}

func (d *artifactsDownload) install() ([]string, error) {
	locations := make([]string, 0, len(d.files))
	for _, file := range d.files {
		if err := utils.MoveStagedArtifact(file.path, file.location); err != nil {
			return nil, fmt.Errorf("failed to store artifact file %s: %w", file.location, err)
		}
		locations = append(locations, file.location)
		log.Info("✅ Successfully saved artifact file: %s", file.location)
	}
	return locations, nil
}

// restoreArtifacts drops what a failed store wrote and puts back what it set aside.
func restoreArtifacts(replaced []replacedArtifact) error {
	var errs []error
	for _, item := range replaced {
		if err := restoreArtifact(item); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func restoreArtifact(item replacedArtifact) error {
	if err := os.RemoveAll(item.path); err != nil {
		return fmt.Errorf("failed to remove %s: %w", item.path, err)
	}
	if item.aside == "" {
		return nil
	}
	if err := renameArtifactPath(item.aside, item.path); err != nil {
		return fmt.Errorf("failed to put back %s: %w", item.path, err)
	}
	return nil
}

// fetchAndStoreArtifacts fetches agent artifacts from API and stores them locally. It reports
// whether the backend said nothing changed since the last full download, whose files it keeps.
// A failed download leaves the artifact folders as they were.
func fetchAndStoreArtifacts(agentsApiClient *clients.AgentsApiClient, mcpSetup agentMCPSetup) (bool, error) {
	download, err := downloadArtifacts(agentsApiClient, mcpSetup)
	if err != nil {
		return false, err
	}
	return download.unchanged, download.store()
}

// After failures that can pass, a start goes on only with an intact download for this agent and MCP setup.
func keepLastArtifacts(agentsApiClient *clients.AgentsApiClient, mcpSetup agentMCPSetup, err error) bool {
	if !isTransientArtifactError(err) {
		return false
	}
	if keptErr := utils.KeptArtifacts(artifactsSetup(agentsApiClient, mcpSetup)); keptErr != nil {
		log.Error("❌ Failed to download the agent's artifacts, with no earlier download to start with: %v", keptErr)
		return false
	}
	log.Error("❌ Failed to download the agent's artifacts, starting with the last download and retrying in %s: %v",
		nextArtifactsRetry(artifactsRetryDeadline(err)).Round(time.Second), err)
	return true
}

// artifactsRetryDeadline is when the backend asked to be tried again, if it did.
func artifactsRetryDeadline(err error) time.Time {
	var statusErr *clients.StatusError
	if errors.As(err, &statusErr) && statusErr.RetryAfter > 0 {
		return time.Now().Add(statusErr.RetryAfter)
	}
	return time.Time{}
}

// nextArtifactsRetry is artifactsRetryInterval, or longer when the backend asked to be left until notBefore.
func nextArtifactsRetry(notBefore time.Time) time.Duration {
	return max(artifactsRetryInterval, time.Until(notBefore))
}

// retryKeptArtifacts refreshes the agent config until it goes through, after a start kept the last
// download. The backend asks for a refresh only when the config changes.
func (c *agentMCPConfig) retryKeptArtifacts(ctx context.Context, notBefore time.Time) {
	for artifactsRetryWait(ctx, nextArtifactsRetry(notBefore)) {
		err := c.refresh()
		if err == nil {
			log.Info("✅ Downloaded the agent's artifacts after the start kept the last ones, new turns use them")
			return
		}
		notBefore = artifactsRetryDeadline(err)
		log.Error("❌ Still on the last downloaded artifacts, retrying in %s: %v",
			nextArtifactsRetry(notBefore).Round(time.Second), err)
	}
}
