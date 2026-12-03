package handlers

import "testing"

// On the person's own machine they can free space; a hosted agent runs in managed mode, where only Nairi can.
func TestTheStillFullTextSaysWhoCanFreeSpaceWhereTheAgentRuns(t *testing.T) {
	cases := []struct{ execUser, want string }{
		{"", "This server is still full, so the job did not start. Free some space, then send your message again."},
		{"agentrunner", "This server is still full, so the job did not start. Contact Nairi support, then send your message again."},
	}
	for _, c := range cases {
		t.Setenv("AGENT_EXEC_USER", c.execUser)
		if got := diskFullGaveUpNotice(); got != c.want {
			t.Errorf("AGENT_EXEC_USER=%q:\n got %q\nwant %q", c.execUser, got, c.want)
		}
	}
}
