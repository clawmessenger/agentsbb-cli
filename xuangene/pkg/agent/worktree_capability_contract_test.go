package agent

import (
	"testing"

	"github.com/xuangene/xuangene/server/pkg/protocol"
)

// The capability token is a cross-version protocol contract: the daemon
// advertises it, the server persists it, and installed clients look for it.
func TestWorktreeCapabilityTokenValue(t *testing.T) {
	if got := protocol.DaemonCapabilityLocalWorktreeV1; got != "local-worktree-v1" {
		t.Errorf("DaemonCapabilityLocalWorktreeV1 = %q, want local-worktree-v1", got)
	}
}
