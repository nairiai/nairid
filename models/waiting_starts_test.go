package models

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWaitingStarts_SavedOnceTheThreadIsToldAndForgottenAfter(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	state := NewAppState("agent", statePath)
	writes := 0
	t.Cleanup(SetAfterPersistForTest(func(string) { writes++ }))
	since := time.Now().Add(-time.Minute).Round(0)

	toldBefore, err := state.TellWaitingStart("cmsg_1", since, time.Time{})
	if err != nil || toldBefore {
		t.Fatalf("the first wait: told before %v, err %v", toldBefore, err)
	}
	if toldBefore, err := state.TellWaitingStart("cmsg_1", time.Now(), time.Time{}); err != nil || !toldBefore {
		t.Fatalf("the second try: told before %v, err %v", toldBefore, err)
	}
	if writes != 1 {
		t.Errorf("the state file was written %d times, want once", writes)
	}

	loaded, err := LoadState(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if got := loaded.WaitingStarts["cmsg_1"]; !got.Since.Equal(since) || !got.Told {
		t.Errorf("the state file holds %+v, want the wait since %v, told", got, since)
	}

	if _, err := state.TellWaitingStart("cmsg_2", time.Now(), since.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, waits := state.GetWaitingStart("cmsg_1"); waits {
		t.Error("a wait that began before the cut-off is still there")
	}
	for _, id := range []string{"cmsg_2", "cmsg_2"} {
		if err := state.ForgetWaitingStart(id); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "waiting_starts") {
		t.Errorf("the state file still has the key with no start waiting:\n%s", data)
	}
	if writes != 3 {
		t.Errorf("the state file was written %d times, want 3", writes)
	}
}
