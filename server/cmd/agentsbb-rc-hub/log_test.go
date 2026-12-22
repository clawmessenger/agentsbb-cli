package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestScrubLogText(t *testing.T) {
	cases := []struct{ in, out string }{
		{"token=abc123 appKey: key999", "token=**** appKey=****"},
		{"content={\"content\":\"secret\"}", ""},
		{"authorization: Bearer xyz", "authorization=****"},
		{"endpoint=\\\\.\\pipe\\agentsbb-rc-hub-0123456789abcdef", ""},
		{"hub started version=0.0.0", "hub started version=0.0.0"},
	}
	for _, tc := range cases {
		got := scrubLogText(tc.in)
		if tc.out != "" && got != tc.out {
			t.Fatalf("scrub(%q)=%q, want %q", tc.in, got, tc.out)
		}
		for _, leaked := range []string{"abc123", "key999", "secret", "xyz", "0123456789abcdef"} {
			if strings.Contains(got, leaked) {
				t.Fatalf("scrub(%q) leaked %q: %q", tc.in, leaked, got)
			}
		}
	}
}

func TestHubLoggerRotationAndRedaction(t *testing.T) {
	dir := t.TempDir()
	logger, err := newHubLogger(dir)
	if err != nil {
		t.Fatal(err)
	}
	payload := strings.Repeat("x ", 1900)
	// ~23 MiB total to force both rotations (10 MiB threshold, 3 files kept).
	for i := 0; i < 6600; i++ {
		logger.Logf("token=supersecret123 filler=%s", payload)
	}
	logger.Close()
	logPath := filepath.Join(dir, "hub.log")
	for _, name := range []string{"hub.log", "hub.log.1", "hub.log.2"} {
		p := filepath.Join(dir, name)
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatalf("missing rotated file %s: %v", name, err)
		}
		if fi.Size() > logMaxBytes+8192 {
			t.Fatalf("%s size=%d exceeds rotation threshold", name, fi.Size())
		}
		if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode=%04o, want 0600", name, fi.Mode().Perm())
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "supersecret123") {
			t.Fatalf("%s leaked token", name)
		}
		line := strings.SplitN(string(raw), "\n", 2)[0]
		var entry struct {
			At  string `json:"at"`
			PID int    `json:"pid"`
			Msg string `json:"msg"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("%s first line not JSON: %v (%q)", name, err, line)
		}
		if entry.At == "" || entry.PID <= 0 || entry.Msg == "" {
			t.Fatalf("%s entry missing fields: %+v", name, entry)
		}
	}
	if _, err := os.Stat(logPath + ".3"); !os.IsNotExist(err) {
		t.Fatalf("unexpected extra rotated file hub.log.3")
	}
}
