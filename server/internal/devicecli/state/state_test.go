package state

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

func TestEnsureStateHomeCreatesDir(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AGENTSBB_HOME", filepath.Join(dir, "home"))
	t.Setenv("CLAWMESSENGER_HOME", "")
	home := EnsureStateHome()
	if home != filepath.Join(dir, "home") {
		t.Fatalf("home = %q", home)
	}
	if info, err := os.Stat(home); err != nil || !info.IsDir() {
		t.Fatalf("state home not created: %v", err)
	}
}

func TestMachineIDStableAndNumeric(t *testing.T) {
	dir := t.TempDir()
	ksPath := filepath.Join(dir, "credentials.json")
	first := MachineID(ksPath)
	if !regexp.MustCompile("^[1-9][0-9]{9}$").MatchString(first) {
		t.Fatalf("machine id %q is not a 10-digit non-zero-led number", first)
	}
	if again := MachineID(ksPath); again != first {
		t.Fatalf("machine id changed: %q -> %q", first, again)
	}
}

func TestKeystoreSaveLoadAndServerMigration(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AGENTSBB_HOME", dir)
	t.Setenv("CLAWMESSENGER_HOME", "")
	ks := &Keystore{Path: filepath.Join(dir, "credentials.json")}
	if err := ks.Save(StoredCredentials{
		NodeID: "node-1", Token: "tok", CredentialID: "cred-1", DeviceSecret: "sec",
		ServerURL: "https://agents.quukk.com",
	}); err != nil {
		t.Fatalf("save: %v", err)
	}
	creds, err := ks.Load()
	if err != nil || creds == nil {
		t.Fatalf("load: %v, %v", creds, err)
	}
	if creds.ServerURL != DefaultServer {
		t.Fatalf("server url = %q, want %q", creds.ServerURL, DefaultServer)
	}
	if creds.NodeID != "node-1" || creds.DeviceSecret != "sec" {
		t.Fatalf("credentials changed: %+v", creds)
	}
	raw, err := os.ReadFile(ks.Path)
	if err != nil {
		t.Fatalf("read saved: %v", err)
	}
	if !regexp.MustCompile("\"serverUrl\": \"https://agentsbb.quukk.com\"").Match(raw) {
		t.Fatalf("migration was not persisted: %s", raw)
	}
}
