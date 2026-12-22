package rchub

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func validTeamEnvelope() TeamEnvelope {
	return TeamEnvelope{
		Kind:           TeamEnvelopeKind,
		V:              TeamEnvelopeVersion,
		TargetDaemonID: "daemon-1",
		WorkspaceID:    "ws-1",
		RunID:          "run-1",
		TargetAgentID:  "agent-1",
		MessageID:      "message-1",
		SentAt:         "2026-12-22T10:00:00Z",
	}
}

func TestParseTeamEnvelopeValid(t *testing.T) {
	env := validTeamEnvelope()
	env.MessageID = `消息-"1"-😀`
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	// Unknown fields must be ignored.
	withExtra := append(raw[:len(raw)-1], []byte(`,"futureField":{"a":1}}`)...)
	parsed, err := ParseTeamEnvelope(withExtra)
	if err != nil {
		t.Fatalf("ParseTeamEnvelope: %v", err)
	}
	if parsed.Kind != TeamEnvelopeKind || parsed.V != TeamEnvelopeVersion ||
		parsed.TargetDaemonID != env.TargetDaemonID || parsed.WorkspaceID != env.WorkspaceID ||
		parsed.RunID != env.RunID || parsed.TargetAgentID != env.TargetAgentID ||
		parsed.MessageID != env.MessageID || parsed.SentAt != env.SentAt {
		t.Fatalf("parsed = %+v, want %+v", parsed, env)
	}
	if !parsed.TargetsDaemon("daemon-1") {
		t.Fatal("TargetsDaemon(daemon-1) = false")
	}
	if parsed.TargetsDaemon("daemon-2") || parsed.TargetsDaemon("") {
		t.Fatal("TargetsDaemon matched wrong/non-empty daemon")
	}
	var nilEnv *TeamEnvelope
	if nilEnv.TargetsDaemon("daemon-1") {
		t.Fatal("nil envelope must not match")
	}

	// Fractional seconds are valid RFC3339.
	env.SentAt = "2026-12-22T10:00:00.123456Z"
	raw, _ = json.Marshal(env)
	if _, err := ParseTeamEnvelope(raw); err != nil {
		t.Fatalf("fractional sentAt rejected: %v", err)
	}
}

func TestParseTeamEnvelopeContent(t *testing.T) {
	raw, _ := json.Marshal(validTeamEnvelope())
	content := string(raw)
	parsed, err := ParseTeamEnvelopeContent(content)
	if err != nil || parsed.MessageID != "message-1" {
		t.Fatalf("ParseTeamEnvelopeContent = %+v, %v", parsed, err)
	}
	if _, err := ParseTeamEnvelopeContent(strings.Repeat("x", MaxTeamEnvelopeBytes+1)); !errors.Is(err, ErrEnvelopeTooLarge) {
		t.Fatalf("oversize content = %v, want ErrEnvelopeTooLarge", err)
	}
}

func TestParseTeamEnvelopeRejects(t *testing.T) {
	mutate := func(fn func(*TeamEnvelope)) []byte {
		e := validTeamEnvelope()
		fn(&e)
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatalf("marshal mutate: %v", err)
		}
		return raw
	}
	tooLong := strings.Repeat("x", maxEnvelopeIDLen+1)
	cases := []struct {
		name string
		raw  []byte
	}{
		{"wrong kind xg_team", mutate(func(e *TeamEnvelope) { e.Kind = "xg_team" })},
		{"empty kind", mutate(func(e *TeamEnvelope) { e.Kind = "" })},
		{"kind uppercase", mutate(func(e *TeamEnvelope) { e.Kind = "Team" })},
		{"v zero", mutate(func(e *TeamEnvelope) { e.V = 0 })},
		{"v two", mutate(func(e *TeamEnvelope) { e.V = 2 })},
		{"empty targetDaemonId", mutate(func(e *TeamEnvelope) { e.TargetDaemonID = "" })},
		{"empty workspaceId", mutate(func(e *TeamEnvelope) { e.WorkspaceID = "" })},
		{"empty runId", mutate(func(e *TeamEnvelope) { e.RunID = "" })},
		{"empty targetAgentId", mutate(func(e *TeamEnvelope) { e.TargetAgentID = "" })},
		{"empty messageId", mutate(func(e *TeamEnvelope) { e.MessageID = "" })},
		{"empty sentAt", mutate(func(e *TeamEnvelope) { e.SentAt = "" })},
		{"sentAt not rfc3339", mutate(func(e *TeamEnvelope) { e.SentAt = "2026-12-22 10:00:00" })},
		{"whitespace padded id", mutate(func(e *TeamEnvelope) { e.TargetDaemonID = " daemon-1" })},
		{"id too long", mutate(func(e *TeamEnvelope) { e.TargetDaemonID = tooLong })},
		{"sentAt too long", mutate(func(e *TeamEnvelope) { e.SentAt = strings.Repeat("x", maxEnvelopeTimeLen+1) })},
		{"trailing garbage", append(mutate(func(e *TeamEnvelope) {}), []byte(" junk")...)},
		{"not object", []byte(`"team"`)},
		{"v as string", []byte(`{"kind":"team","v":"1","targetDaemonId":"d","workspaceId":"w","runId":"r","targetAgentId":"a","messageId":"m","sentAt":"2026-12-22T10:00:00Z"}`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseTeamEnvelope(tc.raw); !errors.Is(err, ErrEnvelopeMalformed) {
				t.Fatalf("ParseTeamEnvelope = %v, want ErrEnvelopeMalformed (raw=%s)", err, tc.raw)
			}
		})
	}
	var nilEnv *TeamEnvelope
	if err := nilEnv.Validate(); !errors.Is(err, ErrEnvelopeMalformed) {
		t.Fatalf("nil Validate = %v, want ErrEnvelopeMalformed", err)
	}
}

func TestParseTeamEnvelopeSizeLimit(t *testing.T) {
	base, err := json.Marshal(validTeamEnvelope())
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	prefix := string(base[:len(base)-1]) + `,"pad":"`
	suffix := `"}`
	padLen := MaxTeamEnvelopeBytes - len(prefix) - len(suffix)
	exact := prefix + strings.Repeat("a", padLen) + suffix
	if len(exact) != MaxTeamEnvelopeBytes {
		t.Fatalf("exact envelope length = %d, want %d", len(exact), MaxTeamEnvelopeBytes)
	}
	if _, err := ParseTeamEnvelope([]byte(exact)); err != nil {
		t.Fatalf("envelope at 4KiB rejected: %v", err)
	}
	over := prefix + strings.Repeat("a", padLen+1) + suffix
	if _, err := ParseTeamEnvelope([]byte(over)); !errors.Is(err, ErrEnvelopeTooLarge) {
		t.Fatalf("envelope over 4KiB = %v, want ErrEnvelopeTooLarge", err)
	}
}
