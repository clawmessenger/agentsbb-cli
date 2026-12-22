// Package state stores per-device credentials and state paths shared with the
// existing TypeScript AgentsBB CLI (~/.agentsbb, migrating from the legacy
// ~/.clawmessenger directory).
package state

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var keystoreMu sync.Mutex

const (
	LegacyHomeDir = ".clawmessenger"
	HomeDir       = ".agentsbb"
	MigrationMark = ".migrated-from-clawmessenger.json"
	DefaultServer = "https://agentsbb.quukk.com"
	MachineIDLen  = 10
)

// StoredCredentials mirrors the TS keystore JSON shape.
type StoredCredentials struct {
	NodeID       string `json:"nodeId"`
	Token        string `json:"token"`
	CredentialID string `json:"credentialId,omitempty"`
	DeviceSecret string `json:"deviceSecret,omitempty"`
	AppKey       string `json:"appKey,omitempty"`
	ServerURL    string `json:"serverUrl"`
	// MachineID and UnifiedAccount are set when the server issues credentials
	// under the single-account identity model. They make the device child
	// route IM messages by envelope instead of by RongCloud user id.
	MachineID      string `json:"machineId,omitempty"`
	UnifiedAccount bool   `json:"unifiedAccount,omitempty"`
	AgentTargetID  string `json:"agentTargetId,omitempty"`
	// RongCloudUser is the shared RongCloud user id in unified-account mode;
	// rc-hub hello and accountKey (appKey + userId) need it up front.
	RongCloudUser string `json:"rongCloudUser,omitempty"`
}

var legacyServerURLs = []string{
	"https://clawmessenger.quukk.com",
	"http://clawmessenger.quukk.com",
	"https://agents.quukk.com",
}

func normalizeServerURL(url string) string {
	return strings.ToLower(strings.TrimRight(strings.TrimSpace(url), "/"))
}

// MigrateServerURL maps retired default domains to DefaultServer.
func MigrateServerURL(creds StoredCredentials) StoredCredentials {
	current := strings.TrimSpace(creds.ServerURL)
	if current == "" {
		return creds
	}
	norm := normalizeServerURL(current)
	legacy := false
	for _, candidate := range legacyServerURLs {
		if normalizeServerURL(candidate) == norm {
			legacy = true
			break
		}
	}
	target := normalizeServerURL(DefaultServer)
	if !legacy || norm == target {
		return creds
	}
	fmt.Fprintf(os.Stderr, "migrated server: %s -> %s\n", current, target)
	creds.ServerURL = target
	return creds
}

// StateHome returns the per-user state directory.
func StateHome() string {
	if override := os.Getenv("AGENTSBB_HOME"); override != "" {
		return override
	}
	if override := os.Getenv("CLAWMESSENGER_HOME"); override != "" {
		return override
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = "."
	}
	return filepath.Join(home, HomeDir)
}

// EnsureStateHome creates the state directory, copying the legacy directory
// once (never rename/delete) when no migration marker exists yet.
func EnsureStateHome() string {
	home := StateHome()
	_ = os.MkdirAll(home, 0o755)
	if _, err := os.Stat(filepath.Join(home, MigrationMark)); err == nil {
		return home
	}
	if os.Getenv("AGENTSBB_HOME") != "" || os.Getenv("CLAWMESSENGER_HOME") != "" {
		return home
	}
	userHome, err := os.UserHomeDir()
	if err != nil || userHome == "" {
		return home
	}
	legacy := filepath.Join(userHome, LegacyHomeDir)
	if _, err := os.Stat(legacy); err != nil {
		return home
	}
	if err := copyTreeNoOverwrite(legacy, home); err != nil {
		return home
	}
	_ = os.WriteFile(filepath.Join(home, MigrationMark), []byte("{\"migratedFrom\":\".clawmessenger\"}\n"), 0o600)
	return home
}

func copyTreeNoOverwrite(src, dst string) error {
	return filepath.WalkDir(src, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil || rel == "." {
			return err
		}
		target := filepath.Join(dst, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if _, err := os.Stat(target); err == nil {
			return nil
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		info, err := entry.Info()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(out, in)
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
}

// KeystorePath is credentials.json under the state home.
func KeystorePath() string {
	return filepath.Join(StateHome(), "credentials.json")
}

// Keystore reads/writes credentials.json.
type Keystore struct {
	Path string
}

func DefaultKeystore() *Keystore {
	return &Keystore{Path: KeystorePath()}
}

func (k *Keystore) Load() (*StoredCredentials, error) {
	data, err := os.ReadFile(k.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var creds StoredCredentials
	if err := json.Unmarshal(data, &creds); err != nil {
		return nil, nil
	}
	migrated := MigrateServerURL(creds)
	if migrated != creds {
		_ = k.Save(migrated)
	}
	return &migrated, nil
}

func (k *Keystore) Save(creds StoredCredentials) error {
	keystoreMu.Lock()
	defer keystoreMu.Unlock()
	// Preserve unified-account fields written by the supervisor: register/pair/
	// login call Save with a fresh struct that does not carry them.
	if raw, rerr := os.ReadFile(k.Path); rerr == nil {
		var existing StoredCredentials
		if json.Unmarshal(raw, &existing) == nil && existing.NodeID == creds.NodeID {
			if !creds.UnifiedAccount && existing.UnifiedAccount {
				creds.UnifiedAccount = true
			}
			if creds.RongCloudUser == "" {
				creds.RongCloudUser = existing.RongCloudUser
			}
			if creds.AppKey == "" {
				creds.AppKey = existing.AppKey
			}
		}
	}
	if err := os.MkdirAll(filepath.Dir(k.Path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(creds, "", "  ")
	if err != nil {
		return err
	}
	return writeKeystoreAtomic(k.Path, append(data, '\n'))
}

// MergeUnifiedAccount atomically merges the unified-account fields into the
// stored keystore without touching token/secret or other fields. A missing
// file is a no-op; a corrupt file is never overwritten.
func (k *Keystore) MergeUnifiedAccount(unifiedAccount bool, rongCloudUser, appKey string) error {
	keystoreMu.Lock()
	defer keystoreMu.Unlock()
	data, err := os.ReadFile(k.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	// Only elevate to unified mode; a stale/non-unified node must never
	// downgrade an existing unified flag.
	if unifiedAccount {
		raw["unifiedAccount"], _ = json.Marshal(true)
	}
	if v := strings.TrimSpace(rongCloudUser); v != "" {
		raw["rongCloudUser"], _ = json.Marshal(v)
	}
	if v := strings.TrimSpace(appKey); v != "" {
		raw["appKey"], _ = json.Marshal(v)
	}
	out, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}
	return writeKeystoreAtomic(k.Path, append(out, '\n'))
}

func writeKeystoreAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".credentials-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := func() { _ = os.Remove(tmp) }
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		cleanup()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		cleanup()
		return err
	}
	// Windows rename can transiently fail while another process reads the file.
	for i := 0; i < 5; i++ {
		if err := os.Rename(tmp, path); err == nil {
			return nil
		} else if i == 4 {
			cleanup()
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
	return nil
}

// MachineID returns the stable per-machine id stored beside the keystore,
// minting a 10-digit numeric id on first use.
func MachineID(keystorePath string) string {
	if keystorePath == "" {
		keystorePath = KeystorePath()
	}
	idPath := filepath.Join(filepath.Dir(keystorePath), "machine_id")
	if data, err := os.ReadFile(idPath); err == nil {
		if existing := strings.TrimSpace(string(data)); existing != "" {
			return existing
		}
	}
	id := randomMachineID(MachineIDLen)
	if err := os.MkdirAll(filepath.Dir(idPath), 0o755); err == nil {
		_ = os.WriteFile(idPath, []byte(id), 0o600)
	}
	return id
}

func randomMachineID(length int) string {
	var b strings.Builder
	for i := 0; i < length; i++ {
		min := int64(0)
		if i == 0 {
			min = 1
		}
		n, err := rand.Int(rand.Reader, big.NewInt(10-min))
		if err != nil {
			n = big.NewInt(0)
		}
		b.WriteByte(byte('0' + min + n.Int64()))
	}
	return b.String()
}
