// Package memory keeps the agent's memory folder, ~/.nairi/memory, the same as its memory in Nairi, and puts
// MEMORY.md and an index of the other files where the agent's harness loads them.
package memory

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/gofrs/flock"

	"nairid/clients"
	"nairid/core/log"
	"nairid/utils"
)

const (
	// The backend takes 16 MB and 1000 changes in one upload. JSON can make text up to six times longer.
	maxUploadBytes   = 2 << 20
	maxUploadChanges = 500
	maxJobIDs        = 20
)

// Timeouts for one Sync. What a sync could not do, the next one does.
const (
	BeforeWorkTimeout = 10 * time.Second // at startup and before a new conversation, which wait for it
	AfterTurnTimeout  = 20 * time.Second

	diskTimeout = 15 * time.Second // for one read or change of the folder
)

// Syncer syncs one agent's memory. One Sync runs at a time.
type Syncer struct {
	client        *clients.AgentsApiClient
	agentType     string
	targetHomeDir string
	dir           string
	statePath     string
	folderLock    string // a file; other processes may sync the same folder
	running       chan struct{}
	sectionGone   bool // the harness file is known to hold no Memory section
	othersCleared bool // so are the files of the harnesses the agent does not run on now
	notOurs       bool // the folder and the Memory section are in use for another agent
	notOursLogged bool
	foldsCase     bool // Notes.md and notes.md are one file here
	canHave       func(name string) bool
	changeFolder  func(ctx context.Context, dir string, change utils.MemoryChange) error
}

// New makes a Syncer that keeps its state in configDir, apart from that of other instances of nairid. targetHomeDir
// is the home of the user the agent runs as; "" is the current user's.
func New(client *clients.AgentsApiClient, configDir, instance, agentType, targetHomeDir string) (*Syncer, error) {
	dir, err := utils.MemoryDir(targetHomeDir)
	if err != nil {
		return nil, err
	}
	return &Syncer{
		client: client, agentType: agentType, targetHomeDir: targetHomeDir, dir: dir,
		statePath:  filepath.Join(configDir, "memory-sync-"+hashOf([]byte(instance))[:16]+".json"),
		folderLock: filepath.Join(os.TempDir(), "nairid-memory-"+hashOf([]byte(dir))[:16]+".lock"),
		running:    make(chan struct{}, 1),
		foldsCase:  runtime.GOOS == "darwin" || runtime.GOOS == "windows",
		canHave:    func(name string) bool { return systemCanHave(runtime.GOOS, name) },

		changeFolder: utils.ChangeMemoryFolder,
	}, nil
}

// Sync uploads what changed in the folder, downloads what is newer in Nairi and rebuilds the Memory section. It
// only logs a failure: memory never fails a turn or a start. jobIDs are the conversations that may have made the
// changes.
func (s *Syncer) Sync(ctx context.Context, jobIDs []string) {
	select {
	case s.running <- struct{}{}:
		defer func() { <-s.running }()
	case <-ctx.Done():
		log.Warn("🧠 Skipped a memory sync: another one is still running")
		return
	}
	// Another process halfway through its download would look like an agent that deleted the rest.
	lock := flock.New(s.folderLock)
	if _, err := lock.TryLockContext(ctx, 50*time.Millisecond); err != nil {
		log.Warn("🧠 Skipped a memory sync, could not lock the folder for it: %v", err)
		return
	}
	defer func() { _ = lock.Close() }()
	if err := s.sync(ctx, jobIDs); err != nil {
		log.Warn("🧠 Failed to sync the agent's memory, the next sync tries again: %v", err)
	}
}

func (s *Syncer) sync(ctx context.Context, jobIDs []string) error {
	state, err := loadState(s.statePath)
	if err != nil {
		return errors.Join(err, s.turnOff())
	}
	owner, err := s.checkOwner(ctx, state)
	if err != nil {
		return errors.Join(err, s.turnOff())
	}
	if s.notOurs && state != nil {
		// Kept as off, so that what is in the folder is never taken for this agent's.
		state = &syncState{AgentID: state.AgentID, Identity: state.Identity}
		if err := state.save(s.statePath); err != nil {
			return errors.Join(err, s.turnOff())
		}
	}
	if state == nil || !state.Enabled {
		return s.download(ctx, state, nil, owner)
	}

	local, err := s.read(ctx, state)
	if err != nil {
		return errors.Join(err, s.turnOff())
	}
	if local.describedBy(state) {
		if changes := local.changes(state); len(changes) > 0 {
			return s.upload(ctx, state, local, changes, jobIDs)
		}
	} else {
		log.Info("🧠 The memory folder is not as the last sync left it, downloading all of it")
	}
	return s.download(ctx, state, local, owner)
}

// checkOwner reads whose folder it is and claims one that lost its owner file. It sets notOurs when the owner is not
// the agent in state. Only the backend's answer can then say that the owner is this agent after all.
func (s *Syncer) checkOwner(ctx context.Context, state *syncState) (owner string, err error) {
	s.notOurs = true
	owner, err = utils.ReadMemoryOwner(s.dir)
	if err != nil {
		return "", err
	}
	if owner == "" && state != nil && state.Enabled {
		if err := utils.ClaimMemoryFolder(ctx, s.dir, state.AgentID); err != nil {
			return "", err
		}
		owner = state.AgentID
	}
	s.notOurs = owner != "" && (state == nil || owner != state.AgentID)
	return owner, nil
}

// diskContext gives work on the folder its own time, so a backend that used up the sync's does not leave the
// folder and the Memory section half done.
func diskContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), diskTimeout)
}

func (s *Syncer) change(ctx context.Context, change utils.MemoryChange) error {
	ctx, cancel := diskContext(ctx)
	defer cancel()
	return s.changeFolder(ctx, s.dir, change)
}

func (s *Syncer) read(ctx context.Context, state *syncState) (*localFiles, error) {
	ctx, cancel := diskContext(ctx)
	defer cancel()
	folder, err := utils.ReadMemoryFolder(ctx, s.dir, maxFileBytes)
	if err != nil {
		return nil, err
	}
	return sortLocalFiles(folder, state), nil
}

// download brings the folder up to Nairi when the folder has nothing to upload. local is nil while memory was off.
func (s *Syncer) download(ctx context.Context, state *syncState, local *localFiles, owner string) error {
	etag := ""
	if state != nil && (!state.Enabled || local.describedBy(state)) {
		etag = state.ETag
	}
	remote, err := s.client.FetchAgentMemory(ctx, etag)
	if err != nil {
		return s.goOnWithout(ctx, state, local, err)
	}
	if remote.NotModified {
		if !state.Enabled {
			return s.turnOff()
		}
		state.Identity = s.client.Identity()
		return s.finish(ctx, state, local, nil)
	}
	if owner == remote.AgentID {
		s.notOurs = false
	}
	if !remote.Enabled {
		if owner != "" && owner == remote.AgentID && (state == nil || !state.Enabled) {
			// Turning memory on or off was cut short, or the state was lost.
			removing := &syncState{AgentID: owner, Removing: true}
			if state != nil && state.AgentID == owner {
				removing.Files = state.Files
			}
			state = removing
		}
		return s.disable(ctx, state, remote.AgentID, remote.Revision, remote.ETag)
	}
	if s.notOurs {
		if !s.notOursLogged {
			log.Error("❌ This agent runs without memory: %s is in use for another agent, %s. Isolate agents on one "+
				"machine from each other, each in its own container, virtual machine or user. If that agent is gone, "+
				"remove %s.owner", s.dir, owner, s.dir)
			s.notOursLogged = true
		}
		return s.turnOff()
	}
	s.notOursLogged = false

	if state == nil || !state.Enabled || state.AgentID != remote.AgentID {
		if owner != remote.AgentID {
			if err := utils.ClaimMemoryFolder(ctx, s.dir, remote.AgentID); err != nil {
				return errors.Join(err, s.turnOff())
			}
		}
		if err := s.clear(ctx, state); err != nil {
			return errors.Join(err, s.turnOff())
		}
		state = &syncState{AgentID: remote.AgentID, Enabled: true}
		local = &localFiles{}
		log.Info("🧠 Memory is on for this agent, in %s", s.dir)
	}
	state.Identity = s.client.Identity()
	// Saved before any file is written: if nairid stops in between, the files are known to be this agent's.
	if err := state.save(s.statePath); err != nil {
		return errors.Join(err, s.turnOff())
	}

	files := remote.Files
	listed := map[string]bool{}
	for _, file := range files {
		listed[file.Path] = true
	}
	for name := range state.Files {
		if !listed[name] {
			files = append(files, clients.AgentMemoryFile{Path: name, Deleted: true})
		}
	}
	if !local.describedBy(state) && local.inTheWay(state, files) {
		// Nobody knows which version this text was written on, so an upload could replace what Nairi has.
		if err := s.setAside(ctx, state.Files); err != nil {
			return errors.Join(err, s.turnOff())
		}
		local = &localFiles{}
	}
	return s.finish(ctx, state, local, &incoming{files: files, revision: remote.Revision, etag: remote.ETag})
}

func (s *Syncer) upload(
	ctx context.Context, state *syncState, local *localFiles, changes []clients.AgentMemoryChange, jobIDs []string,
) error {
	log.Info("🧠 Uploading %d memory change(s)", len(changes))
	since := state.Revision
	newer := map[string]clients.AgentMemoryFile{}
	unsent := map[string]bool{}
	for _, change := range changes {
		unsent[change.Path] = true
	}
	var uploadErr error
	for len(changes) > 0 {
		batch := changes[:batchLength(changes)]
		changes = changes[len(batch):]
		answer, err := s.client.UploadAgentMemory(ctx, clients.AgentMemoryUpload{
			AgentID: state.AgentID, SinceRevision: since,
			JobIDs: append([]string{}, jobIDs[:min(len(jobIDs), maxJobIDs)]...), Changes: batch,
		})
		if errors.Is(err, clients.ErrAgentMemoryOtherAgent) {
			log.Warn("🧠 The memory on disk belongs to another agent, replacing it")
			if err := s.clear(ctx, state); err != nil {
				return errors.Join(err, s.turnOff())
			}
			state = &syncState{AgentID: state.AgentID, Enabled: true}
			return s.download(ctx, state, &localFiles{}, state.AgentID)
		}
		if err != nil {
			uploadErr = err
			break
		}
		if !answer.Enabled {
			return s.disable(ctx, state, state.AgentID, answer.Revision, "")
		}
		since = answer.Revision
		noteResults(state, batch, answer.Results)
		for _, change := range batch {
			delete(unsent, change.Path)
			delete(newer, change.Path) // from an earlier answer, so older than what was sent now
		}
		for _, file := range answer.Files {
			newer[file.Path] = file
		}
	}
	if uploadErr != nil && since == state.Revision && len(newer) == 0 {
		// Nothing went through, or only identical writes, which the next sync can repeat.
		return s.goOnWithout(ctx, state, local, uploadErr)
	}
	state.Identity = s.client.Identity()
	files := make([]clients.AgentMemoryFile, 0, len(newer))
	for _, file := range newer {
		files = append(files, file)
	}
	return errors.Join(uploadErr, s.finish(ctx, state, local, &incoming{files: files, revision: since, unsent: unsent}))
}

func batchLength(changes []clients.AgentMemoryChange) int {
	size := 0
	for i, change := range changes {
		size += len(change.Text()) + len(change.Path)
		if i > 0 && (size > maxUploadBytes || i == maxUploadChanges) {
			return i
		}
	}
	return len(changes)
}

// noteResults takes the changes the backend saved into state. One in conflict keeps its old revision: the answer
// has the current version, and until that is on disk the next upload is a conflict too.
func noteResults(state *syncState, sent []clients.AgentMemoryChange, results []clients.AgentMemoryUploadResult) {
	statuses := map[string]clients.AgentMemoryUploadResult{}
	for _, result := range results {
		statuses[result.Path] = result
	}
	for _, change := range sent {
		result := statuses[change.Path]
		hash := hashOf([]byte(change.Text()))
		delete(state.Refused, change.Path)
		switch result.Status {
		case clients.AgentMemoryApplied:
			if change.Op == clients.AgentMemoryDelete {
				delete(state.Files, change.Path)
			} else {
				setFile(state, change.Path, fileState{Revision: result.Revision, Hash: hash})
			}
		case clients.AgentMemoryConflict:
			log.Info("🧠 A person changed the memory file %q too, their version stays", change.Path)
		case clients.AgentMemoryTooLarge, clients.AgentMemoryInvalid:
			log.Warn("🧠 Nairi did not save the memory file %q: %s", change.Path, result.Status)
			if change.Op == clients.AgentMemoryWrite {
				if state.Refused == nil {
					state.Refused = map[string]refusedFile{}
				}
				state.Refused[change.Path] = refusedFile{Hash: hash, Status: result.Status}
			}
		}
	}
}

func setFile(state *syncState, name string, file fileState) {
	if state.Files == nil {
		state.Files = map[string]fileState{}
	}
	state.Files[name] = file
}

// incoming is what Nairi has that the folder may not.
type incoming struct {
	files    []clients.AgentMemoryFile
	revision int64
	etag     string
	unsent   map[string]bool // local edits that an upload did not get to, which stay as they are
}

// finish writes what came in, saves the state and rebuilds the Memory section from what is then on disk.
func (s *Syncer) finish(ctx context.Context, state *syncState, local *localFiles, in *incoming) error {
	var problems error
	if in != nil {
		settled, err := s.apply(ctx, state, local, in)
		problems = err
		state.ETag = ""
		if settled && state.Token != "" {
			state.Revision = in.revision
			state.ETag = in.etag
		}
	}
	if err := state.save(s.statePath); err != nil {
		problems = errors.Join(problems, err)
	}
	after, err := s.read(ctx, state)
	if err == nil && !after.exists {
		// The agent is told to write there, and its sandbox may allow only a folder that exists.
		err = s.change(ctx, utils.MemoryChange{})
	}
	if err != nil {
		return errors.Join(problems, err, s.turnOff())
	}
	return errors.Join(problems, s.turnOn(state, after))
}

// apply writes files that differ from what is on disk, but none that changed there since local was read: the next
// sync uploads those, as a conflict. settled is false when something Nairi has is not in the folder.
//
// It puts a new token in the folder first and in state last, once all of it is seen to be on disk. If anything goes
// wrong in between, the two differ, so the next sync downloads everything and takes no missing file for a deletion.
func (s *Syncer) apply(
	ctx context.Context, state *syncState, local *localFiles, in *incoming,
) (settled bool, err error) {
	settled = true
	known := local.describedBy(state)
	expected := map[string]string{} // hashes of what a folder that is not known has to hold in the end
	wanted := map[string]clients.AgentMemoryFile{}
	for _, file := range in.files {
		if !file.Deleted && allowedPath(file.Path) && s.canHave(file.Path) {
			expected[file.Path] = hashOf([]byte(file.Content))
		}
		switch {
		case !allowedPath(file.Path):
			log.Warn("🧠 Ignored a memory file with the path %q", file.Path)
		case !s.canHave(file.Path):
			log.Warn("🧠 This system can't have a file called %q, it stays in Nairi only", file.Path)
			delete(state.Files, file.Path)
		case in.unsent[file.Path]:
			settled = false
		case local.blocked(file.Path), refusedAsItIs(state, local, file.Path):
			// The agent's text can't be uploaded, so writing over it would lose it.
			settled = false
		case file.Deleted && local.hashes[file.Path] == "":
			delete(state.Files, file.Path)
		case !file.Deleted && local.hashes[file.Path] == hashOf([]byte(file.Content)):
			setFile(state, file.Path, fileState{Revision: file.Revision, Hash: local.hashes[file.Path]})
		default:
			wanted[file.Path] = file
		}
	}
	if known && len(wanted) == 0 {
		return settled, nil
	}

	now, err := s.read(ctx, state)
	if err != nil {
		return false, err
	}
	if known && !now.describedBy(state) {
		log.Warn("🧠 The memory folder was replaced during a sync, the next one downloads all of it")
		state.Token = ""
		return false, nil
	}
	var deletes []string
	writes := map[string][]byte{}
	for name, file := range wanted {
		switch {
		case now.hashes[name] != local.hashes[name] || now.blocked(name):
			settled = false
			delete(wanted, name)
		case file.Deleted:
			deletes = append(deletes, name)
		default:
			writes[name] = []byte(file.Content)
		}
	}
	slices.Sort(deletes)
	if s.foldsCase {
		for _, name := range caseClashes(now, deletes, writes) {
			log.Warn("🧠 The memory file %q differs from another only in upper and lower case, which this system "+
				"can't have, so it stays in Nairi only", name)
			delete(state.Files, name) // or its absence looks like a deletion
			delete(expected, name)
			delete(wanted, name)
			delete(writes, name)
			if len(deletes) > 0 {
				settled = false // a rename in case only: the old name is gone at the next sync
			}
		}
	}
	if known && len(wanted) == 0 {
		return settled, nil
	}

	token := rand.Text()
	if err := s.change(ctx, utils.MemoryChange{Writes: map[string][]byte{markerFile: []byte(token)}}); err != nil {
		return false, err // nothing else is changed yet
	}
	state.Token = ""
	changeErr := s.change(ctx, utils.MemoryChange{Deletes: deletes, Writes: writes, Before: now.files})
	log.Info("🧠 Updated the memory folder: %d file(s) written, %d removed", len(writes), len(deletes))
	// Only what is really there counts as synced. Otherwise a failed write looks like a deletion next time.
	after, err := s.read(ctx, state)
	if err != nil {
		return false, errors.Join(changeErr, err)
	}
	for name, file := range wanted {
		switch {
		case file.Deleted && after.hashes[name] == "":
			delete(state.Files, name)
		case !file.Deleted && after.hashes[name] == hashOf(writes[name]):
			setFile(state, name, fileState{Revision: file.Revision, Hash: after.hashes[name]})
			delete(state.Refused, name)
		default:
			settled = false
		}
	}

	for name, hash := range expected {
		if !known && after.hashes[name] != hash {
			return false, changeErr
		}
	}
	for name := range state.Files {
		if now.has(name) && !after.has(name) {
			log.Warn("🧠 The memory folder lost files during a sync, the next one downloads all of it")
			return false, changeErr
		}
	}
	state.Token = token
	return settled, changeErr
}

func refusedAsItIs(state *syncState, local *localFiles, name string) bool {
	refused, ok := state.Refused[name]
	return ok && refused.Hash == local.hashes[name]
}

// goOnWithout keeps what is on disk when the backend gave no answer: the last copy stays in use if it is this
// agent's, and there is no memory otherwise.
func (s *Syncer) goOnWithout(ctx context.Context, state *syncState, local *localFiles, cause error) error {
	if errors.Is(cause, clients.ErrAgentMemoryNotFound) {
		return s.turnOff()
	}
	if state == nil || !state.Enabled || !local.describedBy(state) || state.Identity != s.client.Identity() {
		return errors.Join(cause, s.turnOff())
	}
	return errors.Join(cause, s.turnOn(state, local))
}

// clear empties the folder before the agent's memory is first downloaded into it.
func (s *Syncer) clear(ctx context.Context, state *syncState) error {
	if state == nil {
		return s.setAside(ctx, nil)
	}
	if state.Enabled {
		// Saved first: half a folder must not look like deletions.
		reset := &syncState{AgentID: state.AgentID, Enabled: true, Files: state.Files}
		if err := reset.save(s.statePath); err != nil {
			return err
		}
	}
	return s.setAside(ctx, state.Files)
}

// setAside takes the memory folder away. It is deleted only if Nairi has every file in it as it is, by the hashes in
// synced. Otherwise it stays under another name. It is renamed before the check, so nothing is written in between.
func (s *Syncer) setAside(ctx context.Context, synced map[string]fileState) error {
	ctx, cancel := diskContext(ctx)
	defer cancel()
	aside, err := utils.SetMemoryFolderAside(ctx, s.dir)
	if err != nil {
		return fmt.Errorf("failed to take the memory folder away: %w", err)
	}
	if aside == "" {
		return nil
	}
	folder, err := utils.ReadMemoryFolder(ctx, aside, maxFileBytes)
	if err != nil || !allSynced(folder, synced) {
		log.Warn("🧠 %s held files that Nairi does not have, moved it to %s", s.dir, aside)
		return nil
	}
	if err := utils.RemoveMemoryFolder(aside); err != nil {
		return fmt.Errorf("failed to remove %s: %w", aside, err)
	}
	return nil
}

func allSynced(folder *utils.MemoryFolder, synced map[string]fileState) bool {
	for name, content := range folder.Files {
		if name != markerFile && path.Base(name) != ".DS_Store" && synced[name].Hash != hashOf(content) {
			return false
		}
	}
	return len(folder.Large)+len(folder.Skipped) == 0
}

// disable forgets the memory on disk once Nairi says it is off. Nairi keeps the files.
func (s *Syncer) disable(ctx context.Context, state *syncState, agentID string, revision int64, etag string) error {
	err := s.turnOff()
	if state == nil {
		return err // never on, so whatever is in the folder is not nairid's
	}
	if state.Enabled || state.Removing {
		log.Info("🧠 Memory is off for this agent, removing it from disk")
		// Saved first: if this is cut short and memory comes back on, half a folder must not look like deletions.
		removing := &syncState{AgentID: state.AgentID, Removing: true, Files: state.Files}
		if err := removing.save(s.statePath); err != nil {
			return err
		}
		if removeErr := s.setAside(ctx, state.Files); removeErr != nil {
			return errors.Join(err, removeErr)
		}
		if releaseErr := utils.ReleaseMemoryFolder(s.dir); releaseErr != nil {
			return errors.Join(err, fmt.Errorf("failed to release the memory folder: %w", releaseErr))
		}
	}
	off := &syncState{AgentID: agentID, Identity: s.client.Identity(), Revision: revision, ETag: etag}
	return errors.Join(err, off.save(s.statePath))
}

func (s *Syncer) turnOn(state *syncState, local *localFiles) error {
	notSaved := map[string]string{}
	for name, reason := range local.notSaved {
		notSaved[name] = reason
	}
	for name, refused := range state.Refused {
		if !refusedAsItIs(state, local, name) || notSaved[name] != "" {
			continue
		}
		notSaved[name] = invalidReason
		if refused.Status == clients.AgentMemoryTooLarge {
			notSaved[name] = tooLargeReason
		}
	}
	s.sectionGone = false
	s.clearOtherHarnesses()
	err := utils.WriteMemorySection(s.agentType, s.targetHomeDir, renderSection(local.files, notSaved))
	if err != nil {
		return errors.Join(err, s.turnOff())
	}
	clients.SetMemoryDir(s.dir)
	return nil
}

// turnOff stops telling the agent about memory. It leaves the folder alone, and a section of another agent too.
func (s *Syncer) turnOff() error {
	clients.SetMemoryDir("")
	if s.notOurs {
		return nil
	}
	s.clearOtherHarnesses()
	if s.sectionGone {
		return nil
	}
	err := utils.WriteMemorySection(s.agentType, s.targetHomeDir, "")
	s.sectionGone = err == nil
	return err
}

// clearOtherHarnesses takes out the section an agent left behind when it was moved to another harness.
func (s *Syncer) clearOtherHarnesses() {
	if s.othersCleared {
		return
	}
	s.othersCleared = true
	for _, agentType := range []string{"claude", "codex", "opencode"} {
		if agentType == s.agentType {
			continue
		}
		if err := utils.WriteMemorySection(agentType, s.targetHomeDir, ""); err != nil {
			s.othersCleared = false
			log.Warn("🧠 Failed to remove the Memory section for %s: %v", agentType, err)
		}
	}
}
