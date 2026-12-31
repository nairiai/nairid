package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"nairid/clients"
	"nairid/internal/testsupport"
	"nairid/utils"
)

type storedFile struct {
	revision int64
	content  string
	byPerson bool
	deleted  bool
}

// fakeNairi keeps one agent's memory the way the backend's routes for nairid are agreed to.
type fakeNairi struct {
	mu       sync.Mutex
	agentID  string
	enabled  bool
	revision int64
	files    map[string]storedFile
	status   int    // answered to every request when set
	secret   string // hidden in saved text
	refuse   map[string]string
	uploads  []clients.AgentMemoryUpload
	statuses []int // of GETs
	// failAfter fails uploads once this many were handled.
	failAfter int
	onUpload  func() // before an upload is handled
	onFetch   func()
}

func newFakeNairi() *fakeNairi {
	return &fakeNairi{
		agentID:  "cci_1",
		enabled:  true,
		revision: 1,
		files:    map[string]storedFile{},
		refuse:   map[string]string{},
	}
}

func (n *fakeNairi) personWrites(path, content string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.revision++
	n.files[path] = storedFile{revision: n.revision, content: content, byPerson: true}
}

func (n *fakeNairi) personDeletes(path string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.revision++
	n.files[path] = storedFile{revision: n.revision, byPerson: true, deleted: true}
}

func (n *fakeNairi) set(change func()) {
	n.mu.Lock()
	defer n.mu.Unlock()
	change()
}

func (n *fakeNairi) live() map[string]string {
	n.mu.Lock()
	defer n.mu.Unlock()
	live := map[string]string{}
	for path, file := range n.files {
		if !file.deleted {
			live[path] = file.content
		}
	}
	return live
}

func (n *fakeNairi) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hook := n.onFetch
	if r.Method == http.MethodPost {
		hook = n.onUpload
	}
	if hook != nil {
		hook()
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.status != 0 {
		w.WriteHeader(n.status)
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /api/agents/memory":
		n.get(w, r)
	case "POST /api/agents/memory/changes":
		n.post(w, r)
	default:
		w.WriteHeader(http.StatusTeapot)
	}
}

func (n *fakeNairi) get(w http.ResponseWriter, r *http.Request) {
	etag := fmt.Sprintf(`"%s-%d"`, n.agentID, n.revision)
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		n.statuses = append(n.statuses, http.StatusNotModified)
		w.WriteHeader(http.StatusNotModified)
		return
	}
	n.statuses = append(n.statuses, http.StatusOK)
	answer := map[string]any{"agent_id": n.agentID, "enabled": n.enabled, "revision": n.revision, "files": []any{}}
	if n.enabled {
		files := []map[string]any{}
		for path, file := range n.files {
			if !file.deleted {
				files = append(files, map[string]any{"path": path, "revision": file.revision, "content": file.content})
			}
		}
		answer["files"] = files
	}
	_ = json.NewEncoder(w).Encode(answer)
}

func (n *fakeNairi) post(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var upload clients.AgentMemoryUpload
	var raw struct {
		Changes []map[string]any `json:"changes"` // as sent, whatever nairid's own struct makes of it
	}
	if json.Unmarshal(body, &upload) != nil || json.Unmarshal(body, &raw) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if n.failAfter > 0 && len(n.uploads) == n.failAfter {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	n.uploads = append(n.uploads, upload)
	if upload.AgentID != n.agentID {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":"agent_changed"}`))
		return
	}
	if !n.enabled {
		_ = json.NewEncoder(w).Encode(map[string]any{"enabled": false, "revision": n.revision})
		return
	}
	results := []map[string]any{}
	send := map[string]bool{}
	applied := map[string]bool{}
	next := n.revision + 1
	used := false
	for i, change := range upload.Changes {
		_, hasContent := raw.Changes[i]["content"].(string)
		current := n.files[change.Path]
		status := "applied"
		switch {
		case hasContent != (change.Op == "write"):
			status = "invalid"
		case n.refuse[change.Path] != "":
			status = n.refuse[change.Path]
		case change.Op == "write" && !current.deleted && current.revision > 0 && current.content == change.Text():
		case current.byPerson && current.revision > change.BaseRevision &&
			(!current.deleted || current.revision > upload.SinceRevision):
			status = "conflict"
			send[change.Path] = true
		case change.Op == "delete":
			n.files[change.Path] = storedFile{revision: next, deleted: true}
			used = true
		default:
			content := change.Text()
			if n.secret != "" && strings.Contains(content, n.secret) {
				content = strings.ReplaceAll(content, n.secret, "[hidden]")
				send[change.Path] = true
			}
			n.files[change.Path] = storedFile{revision: next, content: content}
			used = true
		}
		applied[change.Path] = status == "applied"
		results = append(results, map[string]any{
			"path": change.Path, "status": status, "revision": n.files[change.Path].revision,
		})
	}
	if used {
		n.revision = next
	}
	files := []map[string]any{}
	for path, file := range n.files {
		if !send[path] && (applied[path] || file.revision <= upload.SinceRevision) {
			continue
		}
		if file.deleted {
			files = append(files, map[string]any{"path": path, "revision": file.revision, "deleted": true})
		} else {
			files = append(files, map[string]any{"path": path, "revision": file.revision, "content": file.content})
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"enabled": true, "revision": n.revision, "results": results, "files": files,
	})
}

// setup is a machine with nairid on it, talking to a fakeNairi.
type setup struct {
	*testing.T
	nairi  *fakeNairi
	url    string
	home   string
	config string
	dir    string
	syncer *Syncer
	// instance is the NAIRI_AGENT_ID.
	instance string
}

func newSetup(t *testing.T) *setup {
	t.Helper()
	t.Setenv("TMPDIR", t.TempDir()) // for the lock file
	nairi := newFakeNairi()
	server := httptest.NewServer(nairi)
	t.Cleanup(server.Close)
	t.Cleanup(func() { clients.SetMemoryDir("") })
	s := &setup{T: t, nairi: nairi, url: server.URL, home: t.TempDir(), config: t.TempDir()}
	s.dir = filepath.Join(s.home, ".nairi", "memory")
	s.restart("key-1")
	return s
}

// restart is a new nairid process, with the given key.
func (s *setup) restart(key string) {
	s.Helper()
	clients.SetMemoryDir("")
	syncer, err := New(clients.NewAgentsApiClient(key, s.url, ""), s.config, s.instance, "claude", s.home)
	if err != nil {
		s.Fatal(err)
	}
	s.syncer = syncer
}

func (s *setup) sync() { s.syncer.Sync(context.Background(), []string{"j_1"}) }

func (s *setup) agentWrites(path, content string) {
	s.Helper()
	full := filepath.Join(s.dir, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		s.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		s.Fatal(err)
	}
}

func (s *setup) agentDeletes(path string) {
	s.Helper()
	if err := os.Remove(filepath.Join(s.dir, filepath.FromSlash(path))); err != nil {
		s.Fatal(err)
	}
}

func (s *setup) onDisk() map[string]string {
	s.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(s.dir, func(path string, entry fs.DirEntry, err error) error {
		if os.IsNotExist(err) || (err == nil && !entry.Type().IsRegular()) {
			return nil
		}
		if err != nil {
			return err
		}
		content, err := os.ReadFile(path)
		rel, _ := filepath.Rel(s.dir, path)
		if rel == markerFile {
			return err
		}
		files[filepath.ToSlash(rel)] = string(content)
		return err
	})
	if err != nil {
		s.Fatal(err)
	}
	return files
}

func (s *setup) section() string {
	content, _ := os.ReadFile(filepath.Join(s.home, ".claude", "rules", "nairi-memory.md"))
	return string(content)
}

func (s *setup) wantDisk(want map[string]string) {
	s.Helper()
	if got := s.onDisk(); !maps.Equal(got, want) {
		s.Fatalf("on disk: %q, want %q", got, want)
	}
}

func (s *setup) wantNairi(want map[string]string) {
	s.Helper()
	if got := s.nairi.live(); !maps.Equal(got, want) {
		s.Fatalf("in Nairi: %q, want %q", got, want)
	}
}

// wantAside checks that a file is in the one folder that was moved aside, and that there is none for "".
func (s *setup) wantAside(path, content string) {
	s.Helper()
	aside, _ := filepath.Glob(s.dir + "-before-*")
	if path == "" && len(aside) == 0 {
		return
	}
	if path == "" || len(aside) != 1 {
		s.Fatalf("moved aside: %q", aside)
	}
	got, err := os.ReadFile(filepath.Join(aside[0], filepath.FromSlash(path)))
	if err != nil || string(got) != content {
		s.Fatalf("%s moved aside holds %q, want %q (%v)", path, got, content, err)
	}
}

func (s *setup) wantOn(on bool) {
	s.Helper()
	if got := clients.MemoryDir() != ""; got != on {
		s.Fatalf("memory passed to the harness: %v, want %v", got, on)
	}
	if got := s.section() != ""; got != on {
		s.Fatalf("Memory section there: %v, want %v", got, on)
	}
}

type files = map[string]string

func TestSyncDownloadsAndWritesTheSection(t *testing.T) {
	s := newSetup(t)
	s.nairi.personWrites("MEMORY.md", "# Memory\n- Dana owns billing\n")
	s.nairi.personWrites("runbooks/deploy.md", "---\ndescription: Deploying acme-api and rolling it back\n---\n# x\n")
	s.sync()

	s.wantDisk(s.nairi.live())
	s.wantOn(true)
	want := `# Memory
Auto-generated from ~/.nairi/memory/. Edit there, not here.
Save or fix lasting facts as you learn them: key ones in MEMORY.md, details in subfolders. No secrets.

<memory_md>
# Memory
- Dana owns billing
</memory_md>

<memory_index>
- runbooks/deploy.md: Deploying acme-api and rolling it back
</memory_index>`
	if got := s.section(); got != want {
		t.Fatalf("section:\n%s\nwant:\n%s", got, want)
	}

	s.sync()
	if got := s.nairi.statuses; !slices.Equal(got, []int{200, 304}) {
		t.Fatalf("GET statuses %v, want a 304 when nothing changed", got)
	}
	if len(s.nairi.uploads) != 0 {
		t.Fatalf("uploaded %v with no local change", s.nairi.uploads)
	}
}

func TestSyncUploadsWhatTheAgentChanged(t *testing.T) {
	s := newSetup(t)
	s.nairi.personWrites("MEMORY.md", "old")
	s.nairi.personWrites("a.md", "a")
	s.sync()
	s.agentWrites("MEMORY.md", "new")
	s.agentWrites("runbooks/new.md", "# New runbook")
	s.agentDeletes("a.md")
	s.sync()

	s.wantNairi(files{"MEMORY.md": "new", "runbooks/new.md": "# New runbook"})
	if !strings.Contains(s.section(), "<memory_md>\nnew\n") ||
		!strings.Contains(s.section(), "- runbooks/new.md: New runbook\n") {
		t.Fatalf("the section was not rebuilt:\n%s", s.section())
	}
	upload := s.nairi.uploads[0]
	if !slices.Equal(upload.JobIDs, []string{"j_1"}) || upload.SinceRevision != 3 || upload.Changes[0].Op != "delete" {
		t.Fatalf("upload %+v", upload)
	}
	s.sync()
	if len(s.nairi.uploads) != 1 {
		t.Fatal("uploaded the same changes again")
	}
}

func TestSectionEditsAreLost(t *testing.T) {
	s := newSetup(t)
	s.nairi.personWrites("MEMORY.md", "fact")
	s.sync()
	before := s.section()
	path := filepath.Join(s.home, ".claude", "rules", "nairi-memory.md")
	if err := os.WriteFile(path, []byte(before+"edited"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.sync()
	if s.section() != before {
		t.Fatalf("section %q", s.section())
	}
}

func TestMovingToAnotherHarnessLeavesNoSectionBehind(t *testing.T) {
	s := newSetup(t)
	s.nairi.personWrites("MEMORY.md", "fact")
	s.sync()
	var err error
	s.syncer, err = New(clients.NewAgentsApiClient("key-1", s.url, ""), s.config, s.instance, "codex", s.home)
	if err != nil {
		t.Fatal(err)
	}
	s.sync()
	agentsMd, _ := os.ReadFile(filepath.Join(s.home, ".codex", "AGENTS.md"))
	if s.section() != "" || !strings.Contains(string(agentsMd), "fact") {
		t.Fatalf("claude has %q, codex has %q", s.section(), agentsMd)
	}
}

func TestFailedUploadIsRepeatedBeforeADownload(t *testing.T) {
	s := newSetup(t)
	s.nairi.personWrites("MEMORY.md", "v1")
	s.sync()
	s.agentWrites("MEMORY.md", "agent")
	s.nairi.set(func() { s.nairi.status = 500 })
	s.sync()
	s.wantDisk(files{"MEMORY.md": "agent"})
	s.wantOn(true)
	if !strings.Contains(s.section(), "agent") {
		t.Fatal("the section does not follow the folder while Nairi is down")
	}

	// The same after a crash: a new process has only the state file.
	s.restart("key-1")
	s.nairi.set(func() { s.nairi.status = 0 })
	s.nairi.personWrites("other.md", "person")
	s.sync()
	want := files{"MEMORY.md": "agent", "other.md": "person"}
	s.wantNairi(want)
	s.wantDisk(want)
}

func TestDownloadFailsAtStartup(t *testing.T) {
	s := newSetup(t)
	s.nairi.personWrites("MEMORY.md", "fact")
	s.nairi.set(func() { s.nairi.status = 503 })
	s.sync()
	s.wantOn(false)

	s.nairi.set(func() { s.nairi.status = 0 })
	s.sync()
	s.nairi.set(func() { s.nairi.status = 503 })
	s.restart("key-1")
	s.sync()
	s.wantOn(true)
	s.wantDisk(files{"MEMORY.md": "fact"})

	// Another key may be another agent's, so its memory waits for an answer.
	s.restart("key-2")
	s.sync()
	s.wantOn(false)
	s.wantDisk(files{"MEMORY.md": "fact"})
}

func TestPersonWinsOnTheSameFile(t *testing.T) {
	s := newSetup(t)
	s.nairi.personWrites("MEMORY.md", "v1")
	s.nairi.personWrites("gone.md", "v1")
	s.sync()
	s.nairi.personWrites("MEMORY.md", "person")
	s.nairi.personDeletes("gone.md")
	s.agentWrites("MEMORY.md", "agent")
	s.agentWrites("gone.md", "agent")
	s.agentWrites("mine.md", "agent")
	s.sync()
	want := files{"MEMORY.md": "person", "mine.md": "agent"}
	s.wantNairi(want)
	s.wantDisk(want)

	// The deletion is processed, so the agent can make the file again.
	s.agentWrites("gone.md", "again")
	s.sync()
	want["gone.md"] = "again"
	s.wantNairi(want)
}

func TestWritesDuringASyncAreNotOverwritten(t *testing.T) {
	s := newSetup(t)
	s.nairi.personWrites("a.md", "v1")
	s.sync()
	s.nairi.personWrites("a.md", "person")
	s.nairi.onFetch = func() { s.agentWrites("a.md", "agent") }
	s.sync()
	s.nairi.onFetch = nil
	s.wantDisk(files{"a.md": "agent"})

	// Its old revision was kept, so this is a conflict and not an overwrite.
	s.sync()
	s.wantDisk(files{"a.md": "person"})
	s.wantNairi(files{"a.md": "person"})
}

func TestVersionSkippedDuringASyncIsDownloadedLater(t *testing.T) {
	s := newSetup(t)
	s.nairi.personWrites("a.md", "v1")
	s.sync()
	s.nairi.personWrites("a.md", "person")
	s.nairi.onFetch = func() { s.agentWrites("a.md", "agent") }
	s.sync()
	s.nairi.onFetch = nil
	s.agentWrites("a.md", "v1") // so there is nothing to upload
	s.sync()
	s.wantDisk(files{"a.md": "person"})
}

func TestWriteDuringAnUploadGoesWithTheNextOne(t *testing.T) {
	s := newSetup(t)
	s.sync()
	s.agentWrites("a.md", "one")
	s.nairi.onUpload = func() { s.agentWrites("a.md", "two") }
	s.sync()
	s.nairi.onUpload = nil
	s.wantDisk(files{"a.md": "two"})
	s.sync()
	s.wantNairi(files{"a.md": "two"})
}

func TestMissingOrEmptyFolderIsNoDeletion(t *testing.T) {
	for _, remove := range []string{"folder", "folder made again"} {
		t.Run(remove, func(t *testing.T) {
			s := newSetup(t)
			s.nairi.personWrites("MEMORY.md", "fact")
			s.nairi.personWrites("a/b.md", "b")
			s.sync()
			s.removeFolder()
			if remove == "folder made again" {
				if err := os.Mkdir(s.dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			// Nairi is down at first, and the agent writes in the empty folder in between.
			s.nairi.set(func() { s.nairi.status = 500 })
			s.sync()
			s.wantOn(false)
			s.agentWrites("new.md", "new")
			s.nairi.set(func() { s.nairi.status = 0 })
			s.sync()
			s.sync()
			want := files{"MEMORY.md": "fact", "a/b.md": "b", "new.md": "new"}
			s.wantDisk(want)
			s.wantNairi(want)
			s.wantOn(true)
		})
	}
}

func TestMemoryOff(t *testing.T) {
	for _, agentChanged := range []bool{false, true} {
		t.Run(fmt.Sprint("agent changed: ", agentChanged), func(t *testing.T) {
			s := newSetup(t)
			s.nairi.personWrites("MEMORY.md", "fact")
			s.sync()
			s.nairi.set(func() { s.nairi.enabled = false; s.nairi.revision++ })
			if agentChanged {
				s.agentWrites("MEMORY.md", "late")
			}
			s.sync()
			s.wantOn(false)
			if _, err := os.Stat(s.dir); !os.IsNotExist(err) {
				t.Fatalf("the folder is still there: %v", err)
			}

			// An older conversation may still write there. That is never uploaded.
			s.agentWrites("leftover.md", "leftover")
			s.sync()
			s.nairi.set(func() { s.nairi.enabled = true; s.nairi.revision++ })
			s.sync()
			s.sync()
			s.wantOn(true)
			s.wantDisk(files{"MEMORY.md": "fact"})
			s.wantNairi(files{"MEMORY.md": "fact"})
			if aside, _ := filepath.Glob(s.dir + "-before-*/leftover.md"); len(aside) != 1 {
				t.Fatal("a file written while memory was off is gone")
			}
		})
	}
}

func TestRemovalCutShortDeletesNothingInNairi(t *testing.T) {
	s := newSetup(t)
	want := files{"MEMORY.md": "fact", "a.md": "a", "dir/b.md": "b"}
	for path, content := range want {
		s.nairi.personWrites(path, content)
	}
	s.sync()
	s.nairi.set(func() { s.nairi.enabled = false; s.nairi.revision++ })
	locked := filepath.Dir(s.dir)
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	s.sync()
	if err := os.Chmod(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	s.wantDisk(want)
	s.agentDeletes("a.md")
	s.agentWrites("late.md", "written while memory was off")
	s.restart("key-1")
	s.nairi.set(func() { s.nairi.enabled = true; s.nairi.revision++ })
	s.sync()
	s.sync()
	s.wantNairi(want)
	s.wantDisk(want)
	s.wantAside("late.md", "written while memory was off")
}

func TestMemoryNeverOnTouchesNothing(t *testing.T) {
	s := newSetup(t)
	s.nairi.enabled = false
	s.agentWrites("own.md", "a person's file")
	s.sync()
	s.wantOn(false)
	s.wantDisk(files{"own.md": "a person's file"})

	// Turned on, files of unknown origin are moved aside, not uploaded or lost.
	s.nairi.set(func() { s.nairi.enabled = true; s.nairi.revision++ })
	s.sync()
	s.sync()
	s.wantDisk(files{})
	s.wantNairi(files{})
	aside, _ := filepath.Glob(s.dir + "-before-*/own.md")
	if len(aside) != 1 {
		t.Fatal("the files were not kept")
	}
	if _, err := os.Stat(s.dir); err != nil {
		t.Fatalf("the agent has no folder to write to: %v", err)
	}
}

func TestBackendWithoutMemoryKeepsFiles(t *testing.T) {
	s := newSetup(t)
	s.nairi.personWrites("MEMORY.md", "fact")
	s.sync()
	s.agentWrites("a.md", "a")
	s.nairi.set(func() { s.nairi.status = 404 })
	s.sync()
	s.wantOn(false)
	s.wantDisk(files{"MEMORY.md": "fact", "a.md": "a"})
	s.nairi.set(func() { s.nairi.status = 0 })
	s.sync()
	s.wantOn(true)
	s.wantNairi(files{"MEMORY.md": "fact", "a.md": "a"})
}

func TestOtherAgentUnderTheSameUser(t *testing.T) {
	for _, agentChanged := range []bool{false, true} {
		t.Run(fmt.Sprint("agent changed: ", agentChanged), func(t *testing.T) {
			s := newSetup(t)
			s.nairi.personWrites("MEMORY.md", "of agent 1")
			s.sync()
			if agentChanged {
				s.agentWrites("secret.md", "of agent 1")
			}
			s.nairi.set(func() {
				s.nairi.agentID = "cci_2"
				s.nairi.files = map[string]storedFile{"MEMORY.md": {revision: 2, content: "of agent 2"}}
			})
			s.restart("key-2")
			s.sync()
			s.sync()
			s.wantDisk(files{"MEMORY.md": "of agent 2"})
			s.wantNairi(files{"MEMORY.md": "of agent 2"})
			s.wantOn(true)
		})
	}
}

// second is another nairid under the same user, with the same config folder and its own agent.
func (s *setup) second() *setup {
	s.Helper()
	nairi := newFakeNairi()
	nairi.agentID = "cci_other"
	server := httptest.NewServer(nairi)
	s.Cleanup(server.Close)
	other := &setup{
		T:        s.T,
		nairi:    nairi,
		url:      server.URL,
		home:     s.home,
		config:   s.config,
		dir:      s.dir,
		instance: "other",
	}
	other.restart("key-other")
	return other
}

func TestTwoAgentsUnderOneUserStayApart(t *testing.T) {
	first := newSetup(t)
	first.nairi.personWrites("MEMORY.md", "first")
	first.sync()
	second := first.second()
	second.nairi.personWrites("MEMORY.md", "second")
	section := first.section()

	second.sync()
	if clients.MemoryDir() != "" {
		t.Fatal("the second agent got the first one's folder")
	}
	first.agentWrites("a.md", "of the first")
	second.sync()
	second.nairi.set(func() { second.nairi.enabled = false; second.nairi.revision++ })
	second.sync()
	second.nairi.set(func() { second.nairi.enabled = true; second.nairi.revision++ })
	first.wantDisk(files{"MEMORY.md": "first", "a.md": "of the first"})
	if first.section() != section {
		t.Fatalf("the second agent changed the first one's section:\n%s", first.section())
	}
	first.sync()
	first.wantNairi(files{"MEMORY.md": "first", "a.md": "of the first"})

	// The folder is free once the first agent's memory is off, and then it is the second's.
	first.nairi.set(func() { first.nairi.enabled = false; first.nairi.revision++ })
	first.sync()
	second.sync()
	second.wantOn(true)
	second.wantDisk(files{"MEMORY.md": "second"})
	first.nairi.set(func() { first.nairi.enabled = true; first.nairi.revision++ })
	first.sync()
	second.agentWrites("b.md", "of the second")
	first.sync()
	second.sync()
	second.wantNairi(files{"MEMORY.md": "second", "b.md": "of the second"})
	first.wantNairi(files{"MEMORY.md": "first", "a.md": "of the first"})
}

func TestFolderTakenOverWhileMemoryWasOn(t *testing.T) {
	first := newSetup(t)
	first.nairi.personWrites("MEMORY.md", "first")
	first.sync()
	// The owner file was removed by hand, and the second agent came first.
	if err := os.Remove(first.dir + ".owner"); err != nil {
		t.Fatal(err)
	}
	second := first.second()
	second.nairi.personWrites("MEMORY.md", "second")
	second.sync()
	second.agentWrites("private.md", "of the second")
	first.sync()
	first.wantNairi(files{"MEMORY.md": "first"})
	if len(first.nairi.uploads) != 0 {
		t.Fatalf("uploaded the second agent's memory: %+v", first.nairi.uploads)
	}
	second.sync()
	second.wantNairi(files{"MEMORY.md": "second", "private.md": "of the second"})
}

func TestFilesOverALimit(t *testing.T) {
	s := newSetup(t)
	s.nairi.personWrites("grows.md", "small")
	s.nairi.personWrites("MEMORY.md", "small")
	s.sync()
	big := strings.Repeat("x", maxFileBytes+1)
	bigMain := strings.Repeat("y", maxMainFileBytes+1)
	s.agentWrites("grows.md", big)
	s.agentWrites("MEMORY.md", bigMain)
	s.agentWrites("binary.md", "\xff\xfe")
	s.agentWrites("zero.md", "a\x00b")
	s.agentWrites("back\\slash.md", "x")
	s.agentWrites("fine.md", "fine")
	s.sync()

	s.wantNairi(files{"grows.md": "small", "MEMORY.md": "small", "fine.md": "fine"})
	for _, name := range []string{"grows.md", "MEMORY.md", "binary.md", "zero.md", "back\\slash.md"} {
		if !strings.Contains(s.section(), "- "+name+": NOT SAVED, ") {
			t.Errorf("the index does not say that %s was not saved", name)
		}
	}
	if len(s.section()) > maxMainFileBytes+4<<10 {
		t.Errorf("the section is %d bytes", len(s.section()))
	}

	// A person's change does not replace text that is nowhere else.
	s.nairi.personWrites("grows.md", "person")
	s.sync()
	if s.onDisk()["grows.md"] != big {
		t.Fatal("the agent's unsaved text is gone")
	}
	s.agentWrites("grows.md", "agent, small again")
	s.sync()
	if got := s.onDisk()["grows.md"]; got != "person" {
		t.Fatalf("grows.md is %q, want the person's version", got)
	}
}

func TestMoreFilesThanFit(t *testing.T) {
	s := newSetup(t)
	s.sync()
	for i := range maxFiles + 3 {
		s.agentWrites(fmt.Sprintf("notes/%03d.md", i), "note")
	}
	s.sync()
	if got := len(s.nairi.live()); got != maxFiles {
		t.Fatalf("%d files in Nairi, want %d", got, maxFiles)
	}
	if got := strings.Count(s.section(), noRoomReason); got != 3 {
		t.Fatalf("the index names %d files without room, want 3", got)
	}
}

func TestRefusedFileIsNotSentAgainAlone(t *testing.T) {
	s := newSetup(t)
	s.sync()
	s.nairi.refuse["a.md"] = "invalid"
	s.agentWrites("a.md", "a")
	s.sync()
	s.sync()
	if len(s.nairi.uploads) != 1 {
		t.Fatalf("%d uploads, want 1", len(s.nairi.uploads))
	}
	if !strings.Contains(s.section(), "- a.md: NOT SAVED, ") {
		t.Fatalf("section:\n%s", s.section())
	}
	s.nairi.set(func() { delete(s.nairi.refuse, "a.md") })
	s.agentWrites("b.md", "b")
	s.sync()
	s.wantNairi(files{"a.md": "a", "b.md": "b"})
	if strings.Contains(s.section(), "NOT SAVED") {
		t.Fatalf("section:\n%s", s.section())
	}
}

func TestHiddenCredentialLeavesTheDisk(t *testing.T) {
	s := newSetup(t)
	s.sync()
	s.nairi.secret = "tok_123"
	s.agentWrites("a.md", "use tok_123")
	s.sync()
	s.wantDisk(files{"a.md": "use [hidden]"})
	s.sync()
	if len(s.nairi.uploads) != 1 {
		t.Fatal("the hidden version was uploaded again")
	}
}

func TestLinksAreNeverFollowed(t *testing.T) {
	s := newSetup(t)
	s.nairi.personWrites("a.md", "a")
	s.nairi.personWrites("dir/b.md", "b")
	s.sync()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "b.md"), []byte("private"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.agentDeletes("a.md")
	if err := os.RemoveAll(filepath.Join(s.dir, "dir")); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"a.md": filepath.Join(outside, "b.md"), "dir": outside, "new.md": outside} {
		if err := os.Symlink(target, filepath.Join(s.dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	s.sync()
	s.wantNairi(files{"a.md": "a", "dir/b.md": "b"})
	if strings.Contains(s.section(), "private") {
		t.Fatal("text behind a link reached the section")
	}

	s.nairi.personWrites("dir/b.md", "person")
	s.nairi.personWrites("dir/c.md", "person")
	s.sync()
	if content, _ := os.ReadFile(filepath.Join(outside, "b.md")); string(content) != "private" {
		t.Fatalf("a download went through a link: %q", content)
	}
	if _, err := os.Lstat(filepath.Join(outside, "c.md")); err == nil {
		t.Fatal("a download went through a link")
	}

	// The whole folder as a link would upload whatever it points to.
	if err := os.RemoveAll(s.dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, s.dir); err != nil {
		t.Fatal(err)
	}
	s.sync()
	s.wantOn(false)
	s.wantNairi(files{"a.md": "a", "dir/b.md": "person", "dir/c.md": "person"})
}

func TestPathsFromNairiStayInTheFolder(t *testing.T) {
	s := newSetup(t)
	for _, path := range []string{"../out.md", "/tmp/out.md", "a/../../out.md", "a//b.md", ".", "", "a\\b.md", "a\nb.md"} {
		s.nairi.personWrites(path, "bad")
	}
	s.nairi.personWrites("good.md", "good")
	s.sync()
	s.wantDisk(files{"good.md": "good"})
	if _, err := os.Stat(filepath.Join(s.home, ".nairi", "out.md")); err == nil {
		t.Fatal("a download left the folder")
	}
}

func TestFileBecomesAFolderAndBack(t *testing.T) {
	s := newSetup(t)
	s.nairi.personWrites("a", "file")
	s.sync()
	s.nairi.personDeletes("a")
	s.nairi.personWrites("a/b.md", "nested")
	s.sync()
	s.wantDisk(files{"a/b.md": "nested"})
	s.nairi.personDeletes("a/b.md")
	s.nairi.personWrites("a", "file")
	s.sync()
	s.wantDisk(files{"a": "file"})
}

func TestBigUploadIsSplit(t *testing.T) {
	s := newSetup(t)
	s.sync()
	want := files{}
	for i := range 18 {
		name := fmt.Sprintf("%02d.md", i)
		want[name] = strings.Repeat("z", 250<<10)
		s.agentWrites(name, want[name])
	}
	s.sync()
	s.wantNairi(want)
	if got := len(s.nairi.uploads); got != 3 {
		t.Fatalf("%d uploads, want 3", got)
	}
	s.sync()
	s.wantDisk(want)
	if got := len(s.nairi.uploads); got != 3 {
		t.Fatalf("%d uploads after another sync, want 3", got)
	}
}

func TestUploadCutShortKeepsUnsentEdits(t *testing.T) {
	s := newSetup(t)
	s.nairi.personWrites("z.md", "v1")
	s.sync()
	s.nairi.personWrites("z.md", "person")
	big := strings.Repeat("b", 250<<10)
	for i := range 9 {
		s.agentWrites(fmt.Sprintf("%d.md", i), big)
	}
	s.agentWrites("z.md", "agent")
	s.nairi.failAfter = 1
	s.sync()
	if got := s.onDisk()["z.md"]; len(s.nairi.uploads) != 1 || got != "agent" {
		t.Fatalf("after %d uploads z.md is %q, want the edit that was not sent", len(s.nairi.uploads), got)
	}
	s.nairi.set(func() { s.nairi.failAfter = 0 })
	s.sync()
	if got := s.onDisk()["z.md"]; got != "person" || len(s.nairi.live()) != 10 {
		t.Fatalf("z.md is %q with %d files in Nairi", got, len(s.nairi.live()))
	}
}

func TestEmptyFileIsUploaded(t *testing.T) {
	s := newSetup(t)
	s.sync()
	s.agentWrites("empty.md", "")
	s.sync()
	s.wantNairi(files{"empty.md": ""})
	s.agentWrites("other.md", "x")
	s.sync()
	s.agentDeletes("empty.md")
	s.sync()
	s.wantNairi(files{"other.md": "x"})
}

func TestNamesThatDifferInCaseOnly(t *testing.T) {
	s := newSetup(t)
	s.syncer.foldsCase = true // so that Linux is tested too
	all := files{"Notes.md": "upper", "notes.md": "lower", "Dir/a.md": "a", "dir/b.md": "b"}
	for path, content := range all {
		s.nairi.personWrites(path, content)
	}
	s.sync()
	s.sync()
	s.wantDisk(files{"Notes.md": "upper", "Dir/a.md": "a"})
	s.wantNairi(all)

	s.agentWrites("Notes.md", "edited")
	s.sync()
	s.sync()
	all["Notes.md"] = "edited"
	s.wantNairi(all)

	// One of the two goes, or a person changes only the case of a name.
	s.nairi.personDeletes("Notes.md")
	s.nairi.personDeletes("Dir/a.md")
	s.sync()
	s.sync()
	s.wantDisk(files{"notes.md": "lower", "dir/b.md": "b"})
	if len(s.nairi.uploads) != 1 {
		t.Fatalf("uploads %+v", s.nairi.uploads)
	}
}

func TestNamesThatDifferInCaseOnlyOnLinux(t *testing.T) {
	s := newSetup(t)
	if s.syncer.foldsCase {
		t.Skip("this system ignores case")
	}
	s.nairi.personWrites("Notes.md", "upper")
	s.nairi.personWrites("notes.md", "lower")
	s.sync()
	s.wantDisk(files{"Notes.md": "upper", "notes.md": "lower"})
}

func TestNameThisSystemCantHave(t *testing.T) {
	for name, want := range map[string]bool{
		"a.md": true, "a:b.md": false, "dir./a.md": false, "a ": false, "what?.md": false,
	} {
		if systemCanHave("windows", name) != want || !systemCanHave("linux", name) {
			t.Errorf("%q: want %v on Windows and true on Linux", name, want)
		}
	}
	s := newSetup(t)
	s.syncer.canHave = func(name string) bool { return systemCanHave("windows", name) }
	want := files{"a:b.md": "x", "good.md": "good"}
	for path, content := range want {
		s.nairi.personWrites(path, content)
	}
	s.sync()
	s.wantDisk(files{"good.md": "good"})
	s.agentWrites("good.md", "better")
	s.sync()
	want["good.md"] = "better"
	s.wantNairi(want)
}

func TestDamagedStateLosesNothing(t *testing.T) {
	s := newSetup(t)
	s.nairi.personWrites("MEMORY.md", "fact")
	s.sync()
	s.agentWrites("a.md", "unsent")
	if err := os.WriteFile(s.syncer.statePath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.restart("key-1")
	s.sync()
	s.wantDisk(files{"MEMORY.md": "fact"})
	if aside, _ := filepath.Glob(s.dir + "-before-*/a.md"); len(aside) != 1 {
		t.Fatal("the unsent file is gone")
	}
}

func TestSlowBackendIsGivenUpOn(t *testing.T) {
	s := newSetup(t)
	s.nairi.personWrites("MEMORY.md", "fact")
	s.sync()
	release := make(chan struct{})
	s.nairi.onFetch = func() { <-release }
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	s.syncer.Sync(ctx, nil)
	if took := time.Since(started); took > 5*time.Second {
		t.Fatalf("the sync took %s", took)
	}
	s.wantOn(true)
}

func TestSyncsAtTheSameTime(t *testing.T) {
	s := newSetup(t)
	s.nairi.personWrites("MEMORY.md", "fact")
	s.sync()
	want := files{"MEMORY.md": "fact"}
	var wg sync.WaitGroup
	for i := range 8 {
		name := fmt.Sprintf("n%d.md", i)
		want[name] = name
		wg.Go(func() {
			s.agentWrites(name, name)
			s.sync()
		})
	}
	wg.Wait()
	s.sync()
	s.wantNairi(want)
	s.wantDisk(want)
}

// The agent runs as a user of its own, so the folder is read and written through sudo.
func TestManagedAgent(t *testing.T) {
	fake := testsupport.InstallFakeAgentUser(t)
	homes := t.TempDir()
	t.Cleanup(utils.SetAgentHomesDirForTest(homes))
	t.Setenv("AGENT_EXEC_USER", "agent")

	s := newSetup(t)
	s.home = filepath.Join(homes, "agent")
	s.dir = filepath.Join(s.home, ".nairi", "memory")
	if err := os.Mkdir(s.home, 0o755); err != nil {
		t.Fatal(err)
	}
	s.restart("key-1")
	s.nairi.personWrites("MEMORY.md", "fact")
	s.nairi.personWrites("it's here/ü $x.md", "odd path")
	s.nairi.personWrites("old/x.md", "x")
	s.sync()
	s.wantDisk(s.nairi.live())
	s.wantOn(true)
	if !strings.Contains(fake.SudoCalls(), "-u agent bash -c") {
		t.Fatal("the folder was not written as the agent user")
	}

	outside := t.TempDir()
	s.agentWrites("MEMORY.md", "agent")
	s.agentWrites("big.md", strings.Repeat("x", maxFileBytes+1))
	s.agentWrites("-n.md", "dash")
	if err := os.Symlink(outside, filepath.Join(s.dir, "link")); err != nil {
		t.Fatal(err)
	}
	s.nairi.personDeletes("old/x.md")
	s.nairi.personWrites("old/y/z.md", "z")
	s.sync()
	want := files{"MEMORY.md": "agent", "-n.md": "dash", "it's here/ü $x.md": "odd path", "old/y/z.md": "z"}
	s.wantNairi(want)
	if !strings.Contains(s.section(), "- big.md: NOT SAVED, "+tooLargeReason) ||
		!strings.Contains(s.section(), "- link: NOT SAVED, "+linkReason) {
		t.Fatalf("section:\n%s", s.section())
	}
	want["big.md"] = strings.Repeat("x", maxFileBytes+1)
	s.wantDisk(want)

	s.nairi.personWrites("link/a.md", "through the link")
	s.sync()
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatal("a download went through a link")
	}

	if err := os.RemoveAll(s.dir); err != nil {
		t.Fatal(err)
	}
	s.sync()
	delete(want, "big.md")
	want["link/a.md"] = "through the link"
	s.wantDisk(want)
	s.wantNairi(want)
}

func (s *setup) removeFolder() {
	s.Helper()
	if err := os.RemoveAll(s.dir); err != nil {
		s.Fatal(err)
	}
}

func TestFolderRemovedDuringASync(t *testing.T) {
	s := newSetup(t)
	s.nairi.personWrites("a.md", "a")
	s.sync()
	s.nairi.personWrites("b.md", "b")
	s.nairi.onFetch = s.removeFolder
	s.sync()
	s.nairi.onFetch = nil
	s.agentWrites("new.md", "new")
	s.sync()
	s.sync()
	want := files{"a.md": "a", "b.md": "b", "new.md": "new"}
	s.wantNairi(want)
	s.wantDisk(want)
}

func TestFolderRemovedJustBeforeTheMarkerIsWritten(t *testing.T) {
	s := newSetup(t)
	s.nairi.personWrites("a.md", "a")
	s.sync()
	s.nairi.personWrites("b.md", "b")
	s.syncer.changeFolder = func(ctx context.Context, dir string, change utils.MemoryChange) error {
		s.syncer.changeFolder = utils.ChangeMemoryFolder
		s.removeFolder()
		return utils.ChangeMemoryFolder(ctx, dir, change)
	}
	s.sync()
	s.sync()
	want := files{"a.md": "a", "b.md": "b"}
	s.wantNairi(want)
	s.wantDisk(want)
}

// writesOnly stands in for the disk: it writes just the files that ok lets through, and then ends as told.
func writesOnly(ok func(name string) bool, end func() error) func(context.Context, string, utils.MemoryChange) error {
	return func(ctx context.Context, dir string, change utils.MemoryChange) error {
		if _, marker := change.Writes[markerFile]; marker {
			return utils.ChangeMemoryFolder(ctx, dir, change)
		}
		maps.DeleteFunc(change.Writes, func(name string, _ []byte) bool { return !ok(name) })
		return errors.Join(utils.ChangeMemoryFolder(ctx, dir, change), end())
	}
}

func (s *setup) crashingSync(ok func(name string) bool) {
	s.syncer.changeFolder = writesOnly(ok, func() error { panic("nairid stops here") })
	defer func() {
		if recover() == nil {
			s.Fatal("the sync did not change the folder")
		}
	}()
	s.sync()
}

func TestCrashAndThenAFullDisk(t *testing.T) {
	s := newSetup(t)
	want := files{"a.md": "a", "b.md": "b", "c.md": "c", "d.md": "d"}
	s.nairi.personWrites("a.md", "a")
	s.nairi.personWrites("b.md", "b")
	s.sync()
	s.nairi.personWrites("c.md", "c")
	s.nairi.personWrites("d.md", "d")
	s.crashingSync(func(name string) bool { return name == "c.md" })
	s.agentDeletes("b.md")
	s.wantDisk(files{"a.md": "a", "c.md": "c"})

	s.restart("key-1")
	s.syncer.changeFolder = writesOnly(
		func(name string) bool { return name != "b.md" }, func() error { return errors.New("disk full") },
	)
	s.sync()
	s.sync()
	s.wantNairi(want)
	s.syncer.changeFolder = utils.ChangeMemoryFolder
	s.sync()
	s.wantNairi(want)
	s.wantDisk(want)
	s.wantAside("", "")
	s.agentDeletes("d.md")
	s.sync()
	delete(want, "d.md")
	s.wantNairi(want)
}

// A file that comes back on disk before the lost folder was downloaded again must not replace the one in Nairi.
func TestSameNameWrittenAfterTheFolderWasLost(t *testing.T) {
	s := newSetup(t)
	s.agentWrites("MEMORY.md", "ignored")
	s.removeFolder()
	s.sync()
	s.agentWrites("MEMORY.md", "all the facts") // the agent's own, so an upload over it is no conflict
	s.sync()
	s.removeFolder()
	s.nairi.set(func() { s.nairi.status = 500 })
	s.sync()
	s.agentWrites("MEMORY.md", "one new fact")
	s.nairi.set(func() { s.nairi.status = 0 })
	s.sync()
	s.sync()
	s.wantNairi(files{"MEMORY.md": "all the facts"})
	s.wantDisk(files{"MEMORY.md": "all the facts"})
	s.wantAside("MEMORY.md", "one new fact")
}

func TestSameNameWrittenDuringTheFirstDownload(t *testing.T) {
	s := newSetup(t)
	s.nairi.files["MEMORY.md"] = storedFile{revision: 1, content: "from another machine"}
	s.syncer.changeFolder = writesOnly(func(string) bool { return false }, func() error {
		s.agentWrites("MEMORY.md", "new")
		return errors.New("disk full")
	})
	s.sync()
	s.syncer.changeFolder = utils.ChangeMemoryFolder
	s.sync()
	s.sync()
	s.wantNairi(files{"MEMORY.md": "from another machine"})
	s.wantDisk(files{"MEMORY.md": "from another machine"})
	s.wantAside("MEMORY.md", "new")
}

func TestRefusedFileInTheWayOfAFolderStays(t *testing.T) {
	s := newSetup(t)
	s.nairi.personWrites("a.md", "a")
	s.sync()
	s.agentWrites("notes", "only here")
	s.nairi.personWrites("notes/work.md", "work")
	s.nairi.refuse["notes"] = "invalid"
	s.sync()
	s.sync()
	s.wantDisk(files{"a.md": "a", "notes": "only here"})
	s.wantNairi(files{"a.md": "a", "notes/work.md": "work"})

	s.agentDeletes("notes")
	s.sync()
	s.wantDisk(files{"a.md": "a", "notes/work.md": "work"})
}

func TestMemoryOffKeepsWhatNairiDoesNotHave(t *testing.T) {
	big := strings.Repeat("x", maxFileBytes+1)
	for name, tt := range map[string]struct{ path, content string }{
		"all synced": {}, "too large": {"big.md", big}, "refused": {"refused.md", "r"}, "never sent": {"late.md", "l"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSetup(t)
			s.nairi.personWrites("MEMORY.md", "fact")
			s.nairi.refuse["refused.md"] = "invalid"
			s.sync()
			if tt.path != "" {
				s.agentWrites(tt.path, tt.content)
			}
			if tt.path != "late.md" {
				s.sync()
			}
			// A key for the whole organization gets no agent id.
			s.nairi.set(func() { s.nairi.enabled, s.nairi.agentID = false, "" })
			s.nairi.set(func() { s.nairi.revision++ })
			s.sync()
			s.sync()
			s.wantOn(false)
			s.wantDisk(files{})
			s.wantAside(tt.path, tt.content)
		})
	}
}

func TestOwnClaudeRuleOfThatNameStays(t *testing.T) {
	s := newSetup(t)
	rule := filepath.Join(s.home, ".claude", "rules", "nairi-memory.md")
	if err := os.MkdirAll(filepath.Dir(rule), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rule, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.nairi.personWrites("MEMORY.md", "fact")
	s.sync()
	s.nairi.set(func() { s.nairi.enabled = false; s.nairi.revision++ })
	s.sync()
	if s.section() != "mine" || clients.MemoryDir() != "" {
		t.Fatalf("the rule holds %q, the memory folder is %q", s.section(), clients.MemoryDir())
	}
}

// Two processes for one agent. The second one's download must not look like deletions to the first.
func TestTwoProcessesForOneAgent(t *testing.T) {
	first := newSetup(t)
	want := files{}
	for i := range 20 {
		name := fmt.Sprintf("n%d.md", i)
		want[name] = name
		first.nairi.personWrites(name, name)
	}
	first.sync()
	second := *first
	second.instance = "second"
	second.restart("key-1")
	// The first one tries while the second one writes, which the lock prevents, and after the second one has died.
	second.crashingSync(func(name string) bool {
		short, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		first.syncer.Sync(short, nil)
		return name == "n0.md"
	})
	first.sync()
	first.wantDisk(want)
	second.restart("key-1")
	second.sync()
	first.sync()
	first.wantNairi(want)
	first.wantDisk(want)
	if len(first.nairi.uploads) != 0 {
		t.Fatal("half a download was uploaded as deletions")
	}
}

func TestFolderReplacedBetweenSyncs(t *testing.T) {
	s := newSetup(t)
	want := files{"MEMORY.md": "facts", "b.md": "b", "new.md": "new"}
	s.nairi.personWrites("MEMORY.md", "facts")
	s.nairi.personWrites("b.md", "b")
	s.sync()
	s.removeFolder()
	s.agentWrites("new.md", "new")
	s.sync()
	s.sync()
	s.wantNairi(want)
	s.wantDisk(want)

	// A known name in the new folder changes nothing.
	s.removeFolder()
	s.agentWrites("MEMORY.md", "one new fact")
	s.sync()
	s.sync()
	s.wantNairi(want)
	s.wantDisk(want)
	s.wantAside("MEMORY.md", "one new fact")
}

func TestAgentCanDeleteEverything(t *testing.T) {
	s := newSetup(t)
	s.nairi.personWrites("MEMORY.md", "fact")
	s.nairi.personWrites("a/b.md", "b")
	s.sync()
	s.agentDeletes("MEMORY.md")
	s.agentDeletes("a/b.md")
	s.sync()
	s.wantNairi(files{})
}

func TestUnsavableFileWrittenDuringASyncStays(t *testing.T) {
	big := strings.Repeat("x", maxFileBytes+1)
	s := newSetup(t)
	s.nairi.personWrites("a.md", "a")
	s.sync()
	s.nairi.personWrites("notes.md", "from a person")
	s.nairi.onFetch = func() { s.agentWrites("notes.md", big) }
	s.sync()
	s.nairi.onFetch = nil
	s.sync()
	s.wantDisk(files{"a.md": "a", "notes.md": big})
	s.wantNairi(files{"a.md": "a", "notes.md": "from a person"})
}

// The agent saves a file after nairid's last look and right before nairid's write.
func TestFileWrittenRightBeforeNairidsWriteStays(t *testing.T) {
	s := newSetup(t)
	s.nairi.personWrites("a.md", "old")
	s.sync()
	s.nairi.personWrites("a.md", "from a person")
	s.nairi.personWrites("new.md", "from a person")
	s.syncer.changeFolder = func(ctx context.Context, dir string, change utils.MemoryChange) error {
		s.agentWrites("a.md", "agent")
		s.agentWrites("new.md", "agent")
		return utils.ChangeMemoryFolder(ctx, dir, change)
	}
	s.sync()
	s.wantDisk(files{"a.md": "agent", "new.md": "agent"})
	s.syncer.changeFolder = utils.ChangeMemoryFolder
	s.sync()
	s.wantDisk(files{"a.md": "from a person", "new.md": "from a person"}) // both were conflicts, which Nairi keeps
	if len(s.nairi.uploads) != 1 {
		t.Fatalf("uploads: %+v", s.nairi.uploads)
	}
}

func TestLinkedDataFolderIsLeftAlone(t *testing.T) {
	for _, linked := range []string{".nairi", ".nairi/memory"} {
		t.Run(linked, func(t *testing.T) {
			s := newSetup(t)
			outside := t.TempDir()
			own := filepath.Join(outside, "memory", "own.md")
			if err := os.MkdirAll(filepath.Dir(own), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(own, []byte("mine"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(filepath.Join(s.home, linked)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(s.home, linked)); err != nil {
				t.Fatal(err)
			}
			s.sync()
			s.sync()
			s.wantOn(false)
			if content, _ := os.ReadFile(own); string(content) != "mine" {
				t.Fatal("the user's folder was moved")
			}
			if entries, _ := os.ReadDir(outside); len(entries) != 1 {
				t.Fatalf("something was written there: %v", entries)
			}
			if info, err := os.Lstat(filepath.Join(s.home, linked)); err != nil || info.Mode()&fs.ModeSymlink == 0 {
				t.Fatalf("the link is gone: %v", err)
			}
		})
	}
}
