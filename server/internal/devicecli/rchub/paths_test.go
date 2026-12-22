package rchub

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestGenerateHubToken(t *testing.T) {
	a, err := GenerateHubToken()
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	b, _ := GenerateHubToken()
	if len(a) != HubTokenBytes*2 || a != strings.ToLower(a) {
		t.Fatalf("token length/case: %q", a)
	}
	if a == b {
		t.Fatalf("two generated tokens are identical")
	}
	for _, r := range a {
		if !strings.ContainsRune("0123456789abcdef", r) {
			t.Fatalf("token has non-hex char %q", r)
		}
	}
}

func TestHubTokenAndInfoAtomicRoundTrip(t *testing.T) {
	dir := t.TempDir()
	token, err := GenerateHubToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteHubToken(dir, token); err != nil {
		t.Fatalf("write token: %v", err)
	}
	got, err := ReadHubToken(dir)
	if err != nil || got != token {
		t.Fatalf("read token=%q err=%v", got, err)
	}
	info := HubInfo{
		ProtocolVersion: ProtocolVersion,
		HubVersion:      "2.0.0",
		PID:             1234,
		Endpoint:        "/tmp/x/hub.sock",
		StartedAt:       "2026-12-22T00:00:00Z",
		AccountKey:      "0123456789abcdef",
	}
	if err := WriteHubInfo(dir, info); err != nil {
		t.Fatalf("write info: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, HubJSONName))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	wantKeys := []string{"protocolVersion", "hubVersion", "pid", "endpoint", "startedAt", "accountKey"}
	if len(m) != len(wantKeys) {
		t.Fatalf("hub.json has %d keys (%v), want %d", len(m), m, len(wantKeys))
	}
	for _, k := range wantKeys {
		if _, ok := m[k]; !ok {
			t.Fatalf("hub.json missing key %q", k)
		}
	}
	read, err := ReadHubInfo(dir)
	if err != nil || read != info {
		t.Fatalf("read info=%+v err=%v", read, err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
	if runtime.GOOS != "windows" {
		for _, name := range []string{HubTokenName, HubJSONName} {
			fi, err := os.Stat(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode().Perm() != 0o600 {
				t.Fatalf("%s mode=%04o, want 0600", name, fi.Mode().Perm())
			}
		}
	}
}

func TestHubLockSingleInstance(t *testing.T) {
	dir := t.TempDir()
	lock, err := AcquireHubLock(dir)
	if err != nil {
		t.Fatalf("first lock: %v", err)
	}
	if !HubLockHeld(dir) {
		t.Fatalf("HubLockHeld=false while lock held")
	}
	if _, err := AcquireHubLock(dir); !errors.Is(err, ErrLockHeld) {
		t.Fatalf("second lock err=%v, want ErrLockHeld", err)
	}
	if err := lock.Release(); err != nil {
		t.Fatalf("release: %v", err)
	}
	if HubLockHeld(dir) {
		t.Fatalf("HubLockHeld=true after release")
	}
	lock2, err := AcquireHubLock(dir)
	if err != nil {
		t.Fatalf("relock: %v", err)
	}
	_ = lock2.Release()
}

func TestPrepareAccountDirTightensAndRejectsSymlink(t *testing.T) {
	if runtime.GOOS != "windows" {
		dir := filepath.Join(t.TempDir(), "0123456789abcdef")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := PrepareAccountDir(dir); err != nil {
			t.Fatalf("prepare: %v", err)
		}
		if err := ValidatePrivateDir(dir); err != nil {
			t.Fatalf("validate: %v", err)
		}
		fi, _ := os.Stat(dir)
		if fi.Mode().Perm() != 0o700 {
			t.Fatalf("mode=%04o, want 0700", fi.Mode().Perm())
		}
	}
	base := t.TempDir()
	target := filepath.Join(base, "real")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if err := PrepareAccountDir(link); err == nil {
		t.Fatalf("PrepareAccountDir accepted a symlink")
	}
	if err := ValidatePrivateDir(link); err == nil {
		t.Fatalf("ValidatePrivateDir accepted a symlink")
	}
}

func TestValidatePrivateFileRejectsSymlinkAndBadMode(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	if err := os.WriteFile(real, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := ValidatePrivateFile(real); err == nil {
			t.Fatalf("ValidatePrivateFile accepted 0644 file")
		}
		if err := os.Chmod(real, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := ValidatePrivateFile(real); err != nil {
			t.Fatalf("ValidatePrivateFile rejected 0600 file: %v", err)
		}
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if err := ValidatePrivateFile(link); err == nil {
		t.Fatalf("ValidatePrivateFile accepted a symlink")
	}
}

func itoaUint32(n uint32) string {
	if n == 0 {
		return "0"
	}
	var b [10]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func TestRemoveFileIfExists(t *testing.T) {
	dir := t.TempDir()
	if err := RemoveFileIfExists(filepath.Join(dir, "missing")); err != nil {
		t.Fatalf("missing: %v", err)
	}
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RemoveFileIfExists(path); err != nil {
		t.Fatalf("existing: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file still present")
	}
}
