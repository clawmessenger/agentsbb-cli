package sourcecontext

import "testing"

func TestSourceContextMaxAgentConstants(t *testing.T) {
	if SourceContextMaxAgentSnapshotBytes != 64<<10 {
		t.Fatalf("Snapshot = %d, want 64KiB", SourceContextMaxAgentSnapshotBytes)
	}
	if SourceContextMaxAgentInputBytes != 72<<10 {
		t.Fatalf("Input = %d, want 72KiB", SourceContextMaxAgentInputBytes)
	}
	if SourceContextMaxAgentPromptBytes != 96<<10 {
		t.Fatalf("Prompt = %d, want 96KiB", SourceContextMaxAgentPromptBytes)
	}
}
