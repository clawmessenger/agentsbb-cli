package state

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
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

func TestKeystoreMergeUnifiedAccountAndSavePreserves(t *testing.T) {
	dir := t.TempDir()
	ks := &Keystore{Path: filepath.Join(dir, "credentials.json")}
	if err := ks.Save(StoredCredentials{
		NodeID: "node-1", Token: "tok", CredentialID: "cred-1", DeviceSecret: "sec",
		ServerURL: "https://example.invalid",
	}); err != nil {
		t.Fatalf("save: %v", err)
	}
	if err := ks.MergeUnifiedAccount(true, "u_1001", "app-key-1"); err != nil {
		t.Fatalf("merge: %v", err)
	}
	creds, err := ks.Load()
	if err != nil || creds == nil {
		t.Fatalf("load: %v %v", creds, err)
	}
	if !creds.UnifiedAccount || creds.RongCloudUser != "u_1001" || creds.AppKey != "app-key-1" {
		t.Fatalf("merged fields missing: %+v", creds)
	}
	if creds.Token != "tok" || creds.CredentialID != "cred-1" || creds.DeviceSecret != "sec" {
		t.Fatalf("merge touched secret fields: %+v", creds)
	}
	// register/pair/login style Save must not wipe supervisor-written fields.
	if err := ks.Save(StoredCredentials{
		NodeID: "node-1", Token: "tok-2", CredentialID: "cred-1", DeviceSecret: "sec",
		ServerURL: "https://example.invalid",
	}); err != nil {
		t.Fatalf("save2: %v", err)
	}
	creds, err = ks.Load()
	if err != nil || creds == nil {
		t.Fatalf("load2: %v %v", creds, err)
	}
	if !creds.UnifiedAccount || creds.RongCloudUser != "u_1001" || creds.AppKey != "app-key-1" || creds.Token != "tok-2" {
		t.Fatalf("save dropped merged fields: %+v", creds)
	}
	// Non-unified merge must not downgrade an existing unified flag.
	if err := ks.MergeUnifiedAccount(false, "u_old", ""); err != nil {
		t.Fatalf("merge false: %v", err)
	}
	creds, _ = ks.Load()
	if !creds.UnifiedAccount {
		t.Fatalf("merge(false) downgraded unifiedAccount: %+v", creds)
	}
	// A new node (re-pair/register) does not inherit the old node's unified fields.
	if err := ks.Save(StoredCredentials{
		NodeID: "node-2", Token: "tok-3", ServerURL: "https://example.invalid",
	}); err != nil {
		t.Fatalf("save new node: %v", err)
	}
	creds, _ = ks.Load()
	if creds.UnifiedAccount || creds.RongCloudUser != "" || creds.AppKey != "" {
		t.Fatalf("new node inherited old unified fields: %+v", creds)
	}
}

func TestKeystoreMergeUnifiedAccountCorruptNotOverwritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	ks := &Keystore{Path: path}
	if err := ks.MergeUnifiedAccount(true, "u_1001", "app-key-1"); err == nil {
		t.Fatal("merge on corrupt keystore succeeded, want error")
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "{not json" {
		t.Fatalf("corrupt keystore was overwritten: %q (err=%v)", raw, err)
	}
}

func TestKeystoreConcurrentMergeAndSave(t *testing.T) {
	dir := t.TempDir()
	ks := &Keystore{Path: filepath.Join(dir, "credentials.json")}
	if err := ks.Save(StoredCredentials{
		NodeID: "node-1", Token: "tok", CredentialID: "cred-1", DeviceSecret: "sec",
		ServerURL: "https://example.invalid",
	}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = ks.MergeUnifiedAccount(true, "u_1001", "app-key-1")
		}()
		go func() {
			defer wg.Done()
			_ = ks.Save(StoredCredentials{
				NodeID: "node-1", Token: "tok", CredentialID: "cred-1", DeviceSecret: "sec",
				ServerURL: "https://example.invalid",
			})
		}()
	}
	wg.Wait()
	creds, err := ks.Load()
	if err != nil || creds == nil {
		t.Fatalf("load after concurrent writes: %v %v", creds, err)
	}
	if !creds.UnifiedAccount || creds.RongCloudUser != "u_1001" || creds.AppKey != "app-key-1" || creds.Token != "tok" {
		t.Fatalf("concurrent writes lost fields: %+v", creds)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("temp files left behind: %v", entries)
	}
	raw, _ := os.ReadFile(ks.Path)
	if strings.Contains(string(raw), ".tmp") {
		t.Fatalf("keystore looks corrupted: %s", raw)
	}
}
