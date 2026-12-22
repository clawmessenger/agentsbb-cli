// Package activity holds the process-stream models shared by agent parsers
// and chat_stream frames.
package activity

type Kind string

const (
	KindSearch  Kind = "search"
	KindFetch   Kind = "fetch"
	KindCommand Kind = "command"
	KindFile    Kind = "file"
	KindTool    Kind = "tool"
)

type Status string

const (
	StatusRunning Status = "running"
	StatusDone    Status = "done"
	StatusFailed  Status = "failed"
)

type Step struct {
	ID           string `json:"id"`
	Kind         Kind   `json:"kind"`
	Label        string `json:"label"`
	Detail       string `json:"detail,omitempty"`
	InputDetail  string `json:"inputDetail,omitempty"`
	OutputDetail string `json:"outputDetail,omitempty"`
	Status       Status `json:"status"`
	StartedAt    int64  `json:"startedAt,omitempty"`
	EndedAt      int64  `json:"endedAt,omitempty"`
}
