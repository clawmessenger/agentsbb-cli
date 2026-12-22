package sourcecontext

const (
	// SourceContextMaxAgentSnapshotBytes is lower because agent mode quotes the
	// snapshot as JSON inside the prompt rather than sending it as a separate message.
	SourceContextMaxAgentSnapshotBytes = 64 << 10
	// SourceContextMaxAgentInputBytes includes the snapshot plus the new instruction.
	SourceContextMaxAgentInputBytes  = 72 << 10
	SourceContextMaxAgentPromptBytes = 96 << 10
)
