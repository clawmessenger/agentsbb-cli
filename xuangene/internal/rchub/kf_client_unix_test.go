//go:build !windows

package rchub

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateEndpointChecksDirectoryAndSocketPermissions(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "hub.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()
	if err := os.Chmod(sock, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := validateEndpoint(sock); err != nil {
		t.Fatalf("valid endpoint rejected: %v", err)
	}

	if err := os.Chmod(sock, 0o666); err != nil {
		t.Fatal(err)
	}
	if err := validateEndpoint(sock); err == nil {
		t.Fatal("socket mode 0666 must be rejected")
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := validateEndpoint(sock); err == nil {
		t.Fatal("directory mode 0755 must be rejected")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	// A non-socket path at the endpoint must be rejected before dial.
	notSock := filepath.Join(dir, "not.sock")
	if err := os.WriteFile(notSock, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := validateEndpoint(notSock); err == nil {
		t.Fatal("regular file at endpoint must be rejected")
	}
}

func TestValidateEndpointFallbackPathPermissions(t *testing.T) {
	longDir := filepath.Join(t.TempDir(), strings.Repeat("a", 120))
	key := "abcdef0123456789"
	endpoint, err := endpointFor(longDir, key)
	if err != nil {
		t.Fatalf("endpointFor fallback: %v", err)
	}
	if !strings.Contains(endpoint, key+string(os.PathSeparator)+"hub.sock") {
		t.Fatalf("fallback endpoint = %q", endpoint)
	}
	base := filepath.Dir(filepath.Dir(endpoint))
	if _, err := os.Stat(base); err == nil {
		if err := checkPrivateDir(base); err != nil {
			t.Skipf("shared fallback base already exists with different state: %v", err)
		}
	} else if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatalf("mkdir fallback base: %v", err)
	}
	dir := filepath.Dir(endpoint)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)

	ln, err := net.Listen("unix", endpoint)
	if err != nil {
		t.Fatalf("listen fallback: %v", err)
	}
	defer ln.Close()
	if err := os.Chmod(endpoint, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := validateEndpoint(endpoint); err != nil {
		t.Fatalf("valid fallback endpoint rejected: %v", err)
	}

	if err := os.Chmod(endpoint, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := validateEndpoint(endpoint); err == nil {
		t.Fatal("fallback socket mode 0644 must be rejected")
	}
	if err := os.Chmod(endpoint, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := validateEndpoint(endpoint); err == nil {
		t.Fatal("fallback directory mode 0755 must be rejected")
	}
}

func TestEnsureHubRejectsUnsafeExistingDirectories(t *testing.T) {
	m := NewManager(ManagerConfig{})
	accountDir := t.TempDir()
	if err := os.Chmod(accountDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := m.ensureHub(t.Context(), accountDir, filepath.Join(accountDir, "hub.sock")); err == nil {
		t.Fatal("unsafe existing accountDir must be rejected")
	}

	// Fallback directory already exists with wrong permissions.
	accountDir2 := t.TempDir()
	if err := os.Chmod(accountDir2, 0o700); err != nil {
		t.Fatal(err)
	}
	badFallback := t.TempDir()
	if err := os.Chmod(badFallback, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := m.ensureHub(t.Context(), accountDir2, filepath.Join(badFallback, "hub.sock")); err == nil {
		t.Fatal("unsafe existing fallback directory must be rejected")
	}
}
