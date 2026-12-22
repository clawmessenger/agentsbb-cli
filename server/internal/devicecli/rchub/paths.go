package rchub

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// On-disk names and limits (protocol §2).
const (
	HubLockName            = "hub.lock"
	HubJSONName            = "hub.json"
	HubTokenName           = "hub.token"
	HubLogName             = "hub.log"
	UnixSocketName         = "hub.sock"
	HubTokenBytes          = 32
	MaxUnixSocketPathBytes = 100
	EnvHubDir              = "RC_HUB_DIR"
)

// ErrLockHeld is returned when another hub already owns hub.lock.
var ErrLockHeld = errors.New("rchub: hub lock held by another process")

// HubInfo is the exactly-6-field hub.json discovery file (no credentials).
type HubInfo struct {
	ProtocolVersion int    `json:"protocolVersion"`
	HubVersion      string `json:"hubVersion"`
	PID             int    `json:"pid"`
	Endpoint        string `json:"endpoint"`
	StartedAt       string `json:"startedAt"`
	AccountKey      string `json:"accountKey"`
}

// LockHandle is a held OS-level exclusive lock on hub.lock.
type LockHandle interface {
	Release() error
}

// HubListener is a same-user-only local IPC listener.
type HubListener interface {
	Accept() (Conn, error)
	Close() error
	Endpoint() string
}

// ProcessTree reaps a detached child and all of its descendants.
type ProcessTree interface {
	Kill() error
	Close() error
}

// AccountDir returns <root>/<accountKey>.
func AccountDir(root, accountKey string) string {
	return filepath.Join(root, accountKey)
}

// ResolveHubRootDir picks --hub-dir, then RC_HUB_DIR, then the platform default.
func ResolveHubRootDir(flagDir string) string {
	if strings.TrimSpace(flagDir) != "" {
		return flagDir
	}
	if env := strings.TrimSpace(os.Getenv(EnvHubDir)); env != "" {
		return env
	}
	return DefaultHubRootDir()
}

// GenerateHubToken returns 32 random bytes as 64 lowercase hex characters.
func GenerateHubToken() (string, error) {
	buf := make([]byte, HubTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// WriteHubToken atomically writes hub.token (0600 / current user only).
func WriteHubToken(accountDir, token string) error {
	return writePrivateFile(accountDir, HubTokenName, []byte(token))
}

// ReadHubToken validates and reads hub.token, trimming only trailing CR/LF.
func ReadHubToken(accountDir string) (string, error) {
	path := filepath.Join(accountDir, HubTokenName)
	if err := ValidatePrivateFile(path); err != nil {
		return "", err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(raw), "\r\n"), nil
}

// WriteHubInfo atomically writes the 6-field hub.json (0600 / current user only).
func WriteHubInfo(accountDir string, info HubInfo) error {
	raw, err := json.Marshal(info)
	if err != nil {
		return err
	}
	return writePrivateFile(accountDir, HubJSONName, raw)
}

// ReadHubInfo validates and reads hub.json.
func ReadHubInfo(accountDir string) (HubInfo, error) {
	var info HubInfo
	path := filepath.Join(accountDir, HubJSONName)
	if err := ValidatePrivateFile(path); err != nil {
		return info, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return info, err
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		return info, err
	}
	return info, nil
}

// HardenPrivateFile tightens an existing file to the current user only
// (0600 on Unix, current-user-only DACL on Windows).
func HardenPrivateFile(path string) error { return hardenPrivateFile(path) }

// RemoveFileIfExists removes path, ignoring a missing file.
func RemoveFileIfExists(path string) error {
	err := os.Remove(path)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func writePrivateFile(dir, name string, data []byte) error {
	tmp, err := os.CreateTemp(dir, ".tmp-"+name+"-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := hardenPrivateFile(tmpName); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, filepath.Join(dir, name)); err != nil {
		return err
	}
	return hardenPrivateFile(filepath.Join(dir, name))
}

// ReadControlResponse reads one JSON-lines frame from conn with a deadline.
func ReadControlResponse(conn Conn, timeout time.Duration) (map[string]any, error) {
	if d, ok := conn.(deadlineConn); ok {
		_ = d.SetReadDeadline(time.Now().Add(timeout))
	}
	buf := make([]byte, 0, 4096)
	one := make([]byte, 1)
	for len(buf) < FrameMaxBytes {
		n, err := conn.Read(one[:])
		if n > 0 {
			if one[0] == '\n' {
				line := buf
				if n := len(line); n > 0 && line[n-1] == '\r' {
					line = line[:n-1]
				}
				frame, code := DecodeFrame(line)
				if code != "" {
					return nil, fmt.Errorf("control response decode: %s", code)
				}
				return frame, nil
			}
			buf = append(buf, one[0])
			continue
		}
		if err != nil {
			return nil, err
		}
	}
	return nil, errors.New("rchub: control response too large")
}

// HubLockHeld probes whether hub.lock is currently held by a live hub.
func HubLockHeld(accountDir string) bool {
	lock, err := AcquireHubLock(accountDir)
	if err != nil {
		return errors.Is(err, ErrLockHeld)
	}
	_ = lock.Release()
	return false
}
