//go:build !windows

package rchub

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestUnixSocketPermissionsAndPeerCheck(t *testing.T) {
	accountKey := "0123456789abcdef"
	accountDir := filepath.Join(t.TempDir(), accountKey)
	if err := PrepareAccountDir(accountDir); err != nil {
		t.Fatalf("prepare dir: %v", err)
	}
	endpoint, err := ResolveEndpoint(accountDir, accountKey)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if endpoint != filepath.Join(accountDir, UnixSocketName) {
		t.Fatalf("endpoint=%q, want in account dir", endpoint)
	}
	ln, err := ListenHub(endpoint)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = ln.Close(); _ = RemoveEndpoint(endpoint) }()
	fi, err := os.Lstat(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode=%04o, want 0600", fi.Mode().Perm())
	}
	if fi.Mode()&os.ModeSocket == 0 {
		t.Fatalf("endpoint is not a socket: %v", fi.Mode())
	}
	accepted := make(chan Conn, 1)
	acceptErr := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			acceptErr <- err
			return
		}
		accepted <- c
	}()
	client, err := DialHub(endpoint, 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = client.Close() }()
	if _, err := client.Write([]byte("ping\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	select {
	case err := <-acceptErr:
		t.Fatalf("accept: %v", err)
	case server := <-accepted:
		defer func() { _ = server.Close() }()
		if d, ok := server.(interface{ SetReadDeadline(time.Time) error }); ok {
			_ = d.SetReadDeadline(time.Now().Add(2 * time.Second))
		}
		buf := make([]byte, 5)
		n, err := server.Read(buf)
		if err != nil || string(buf[:n]) != "ping\n" {
			t.Fatalf("server read=%q err=%v", string(buf[:n]), err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("accept timed out")
	}
}

func TestUnixLongPathFallsBackToTempDir(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	// Build an account dir path > MaxUnixSocketPathBytes.
	deep := tmp
	for len(filepath.Join(deep, "0123456789abcdef", UnixSocketName)) <= MaxUnixSocketPathBytes {
		deep = filepath.Join(deep, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	}
	accountKey := "0123456789abcdef"
	accountDir := filepath.Join(deep, accountKey)
	if err := PrepareAccountDir(accountDir); err != nil {
		t.Fatalf("prepare long dir: %v", err)
	}
	fallbackDir := filepath.Join(tmp, "agentsbb-rc-hub-"+itoaUint32(uint32(os.Getuid())), accountKey)
	// Pre-create the fallback dir with loose permissions to check tightening.
	if err := os.MkdirAll(fallbackDir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(fallbackDir, 0o777); err != nil {
		t.Fatal(err)
	}
	endpoint, err := ResolveEndpoint(accountDir, accountKey)
	if err != nil {
		t.Fatalf("resolve long: %v", err)
	}
	if len(endpoint) > MaxUnixSocketPathBytes {
		t.Fatalf("endpoint too long (%d): %s", len(endpoint), endpoint)
	}
	if !strings.HasPrefix(endpoint, fallbackDir) {
		t.Fatalf("endpoint=%q, want under fallback %q", endpoint, fallbackDir)
	}
	fi, err := os.Stat(fallbackDir)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Fatalf("fallback dir mode=%04o, want 0700", fi.Mode().Perm())
	}
	st := fi.Sys().(*syscall.Stat_t)
	if int(st.Uid) != os.Getuid() {
		t.Fatalf("fallback dir uid=%d, want %d", st.Uid, os.Getuid())
	}
	ln, err := ListenHub(endpoint)
	if err != nil {
		t.Fatalf("listen fallback: %v", err)
	}
	_ = ln.Close()
	_ = RemoveEndpoint(endpoint)
}

func TestUnixFallbackRejectsPreCreatedMidDir(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	deep := tmp
	for len(filepath.Join(deep, "0123456789abcdef", UnixSocketName)) <= MaxUnixSocketPathBytes {
		deep = filepath.Join(deep, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	}
	accountKey := "0123456789abcdef"
	accountDir := filepath.Join(deep, accountKey)
	if err := PrepareAccountDir(accountDir); err != nil {
		t.Fatalf("prepare long dir: %v", err)
	}
	uidDir := filepath.Join(tmp, "agentsbb-rc-hub-"+itoaUint32(uint32(os.Getuid())))
	other := filepath.Join(tmp, "elsewhere")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, uidDir); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, err := ResolveEndpoint(accountDir, accountKey); err == nil {
		t.Fatalf("ResolveEndpoint accepted symlinked uid fallback dir")
	}
	// Replace with a regular file: must also be rejected.
	if err := os.Remove(uidDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(uidDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveEndpoint(accountDir, accountKey); err == nil {
		t.Fatalf("ResolveEndpoint accepted file at uid fallback dir")
	}
}
