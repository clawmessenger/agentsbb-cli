package rchub

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	TeamEnvelopeKind     = "team"
	TeamEnvelopeVersion  = 1
	MaxTeamEnvelopeBytes = 4 << 10
)

var (
	ErrEnvelopeTooLarge  = errors.New("rchub: team envelope exceeds 4KiB")
	ErrEnvelopeMalformed = errors.New("rchub: team envelope malformed")
)

// TeamEnvelope is the minimal wake payload carried in xuangene_team message
// content (design v6 §13.2 #9). It carries no body; the daemon only treats a
// valid, targeted envelope as a hint to claim authoritative deliveries from
// the server. Unknown fields are ignored during decoding.
type TeamEnvelope struct {
	Kind           string `json:"kind"`
	V              int    `json:"v"`
	TargetDaemonID string `json:"targetDaemonId"`
	WorkspaceID    string `json:"workspaceId"`
	RunID          string `json:"runId"`
	TargetAgentID  string `json:"targetAgentId"`
	MessageID      string `json:"messageId"`
	SentAt         string `json:"sentAt"`
}

// TeamEnvelope field limits (xuangene contract §2.2). The whole envelope is
// additionally capped at MaxTeamEnvelopeBytes.
const (
	maxEnvelopeIDLen   = 128
	maxEnvelopeTimeLen = 64
)

// ParseTeamEnvelope parses and validates a raw team envelope. Oversize input
// fails before JSON parsing; malformed JSON, wrong kind/version or empty/typed
// wrong fields are rejected.
func ParseTeamEnvelope(data []byte) (*TeamEnvelope, error) {
	if len(data) > MaxTeamEnvelopeBytes {
		return nil, ErrEnvelopeTooLarge
	}
	var env TeamEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrEnvelopeMalformed, err)
	}
	if err := env.Validate(); err != nil {
		return nil, err
	}
	return &env, nil
}

// ParseTeamEnvelopeContent parses team envelope JSON carried in a bridge
// message content string (which must already be the raw JSON text).
func ParseTeamEnvelopeContent(content string) (*TeamEnvelope, error) {
	if len(content) > MaxTeamEnvelopeBytes {
		return nil, ErrEnvelopeTooLarge
	}
	return ParseTeamEnvelope([]byte(content))
}

// Validate checks the frozen shape: kind "team", v 1, all ids non-empty and
// bounded, sentAt RFC3339. Field values are compared as-is (no trimming).
func (e *TeamEnvelope) Validate() error {
	if e == nil {
		return fmt.Errorf("%w: nil envelope", ErrEnvelopeMalformed)
	}
	if e.Kind != TeamEnvelopeKind {
		return fmt.Errorf("%w: kind %q (want %q)", ErrEnvelopeMalformed, e.Kind, TeamEnvelopeKind)
	}
	if e.V != TeamEnvelopeVersion {
		return fmt.Errorf("%w: v %d (want %d)", ErrEnvelopeMalformed, e.V, TeamEnvelopeVersion)
	}
	fields := []struct {
		name  string
		value string
		max   int
	}{
		{"targetDaemonId", e.TargetDaemonID, maxEnvelopeIDLen},
		{"workspaceId", e.WorkspaceID, maxEnvelopeIDLen},
		{"runId", e.RunID, maxEnvelopeIDLen},
		{"targetAgentId", e.TargetAgentID, maxEnvelopeIDLen},
		{"messageId", e.MessageID, maxEnvelopeIDLen},
		{"sentAt", e.SentAt, maxEnvelopeTimeLen},
	}
	for _, f := range fields {
		if f.value == "" {
			return fmt.Errorf("%w: %s is empty", ErrEnvelopeMalformed, f.name)
		}
		if len(f.value) > f.max {
			return fmt.Errorf("%w: %s exceeds %d bytes", ErrEnvelopeMalformed, f.name, f.max)
		}
		if f.value != strings.TrimSpace(f.value) {
			return fmt.Errorf("%w: %s has surrounding whitespace", ErrEnvelopeMalformed, f.name)
		}
	}
	if _, err := time.Parse(time.RFC3339Nano, e.SentAt); err != nil {
		return fmt.Errorf("%w: sentAt is not RFC3339: %v", ErrEnvelopeMalformed, err)
	}
	return nil
}

// TargetsDaemon reports whether the envelope is addressed to daemonID.
func (e *TeamEnvelope) TargetsDaemon(daemonID string) bool {
	return e != nil && daemonID != "" && e.TargetDaemonID == daemonID
}
