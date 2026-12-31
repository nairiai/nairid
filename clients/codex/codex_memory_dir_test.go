package codex

import (
	"slices"
	"testing"

	"nairid/clients"
)

func TestMemoryDirIsWritableOnlyOutsideBypass(t *testing.T) {
	stubCodexVersion(t, "codex-cli 0.180.0\n", nil)
	clients.SetMemoryDir("/mem")
	t.Cleanup(func() { clients.SetMemoryDir("") })
	secure := NewCodexClient("acceptEdits", "/work")
	bypass := NewCodexClient("bypassPermissions", "/work")
	options := &clients.CodexOptions{OutboundDir: "/out"}

	args := secure.buildBaseArgs(t.Context(), options)
	at := slices.Index(args, "--add-dir")
	if at < 0 || !slices.Equal(args[at:at+4], []string{"--add-dir", "/out", "--add-dir", "/mem"}) {
		t.Errorf("exec got %q", args)
	}
	if args := secure.buildBaseArgs(t.Context(), nil); !slices.Contains(args, "/mem") {
		t.Errorf("exec without options got %q", args)
	}
	const roots = `sandbox_workspace_write.writable_roots=["/out","/mem"]`
	if args := secure.buildServerArgs(t.Context(), options); !slices.Contains(args, roots) {
		t.Errorf("the app server got %q", args)
	}
	if slices.Contains(bypass.buildBaseArgs(t.Context(), options), "/mem") {
		t.Error("exec in bypass mode got the folder")
	}
	if slices.Contains(bypass.buildServerArgs(t.Context(), options), roots) {
		t.Error("the app server in bypass mode got the folder")
	}
}
