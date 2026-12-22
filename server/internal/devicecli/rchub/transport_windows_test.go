//go:build windows

package rchub

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func daclSDDL(t *testing.T, path string) string {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("GetNamedSecurityInfo(%s): %v", path, err)
	}
	return sd.String()
}

func assertUserOnlyDACL(t *testing.T, path string) {
	t.Helper()
	_, sid, err := currentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	sddl := daclSDDL(t, path)
	if !strings.Contains(sddl, "D:P") {
		t.Fatalf("%s DACL is not protected: %s", path, sddl)
	}
	// Tokens that SDDL may print instead of the raw SID for principal users.
	allowed := map[string]bool{sid: true}
	if strings.HasSuffix(sid, "-500") {
		allowed["LA"] = true // local Administrator account alias
		allowed["BA"] = true
	}
	re := regexp.MustCompile(`\(A;[^;]*;[^;]*;[^;]*;[^;]*;([^)]+)\)`)
	matches := re.FindAllStringSubmatch(sddl, -1)
	if len(matches) == 0 {
		t.Fatalf("%s DACL has no allow ACEs: %s", path, sddl)
	}
	for _, m := range matches {
		trustee := m[1]
		if !allowed[trustee] {
			t.Fatalf("%s DACL grants %q (want only %s): %s", path, trustee, sid, sddl)
		}
	}
	// Owner-only DACL: no broad well-known groups.
	for _, bad := range []string{";;WD)", ";;BU)", ";;AU)", ";;SU)", ";;SY)"} {
		if strings.Contains(sddl, bad) {
			t.Fatalf("%s DACL grants well-known broad trustee %s: %s", path, bad, sddl)
		}
	}
}

func TestWindowsDirAndTokenHaveCurrentUserOnlyDACL(t *testing.T) {
	accountDir := filepath.Join(t.TempDir(), "0123456789abcdef")
	if err := PrepareAccountDir(accountDir); err != nil {
		t.Fatalf("prepare dir: %v", err)
	}
	assertUserOnlyDACL(t, accountDir)
	token, err := GenerateHubToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteHubToken(accountDir, token); err != nil {
		t.Fatalf("write token: %v", err)
	}
	assertUserOnlyDACL(t, filepath.Join(accountDir, HubTokenName))
	if err := WriteHubInfo(accountDir, HubInfo{ProtocolVersion: ProtocolVersion, HubVersion: "2.0.0", PID: 1, Endpoint: `\\.\pipe\x`, StartedAt: "2026-12-22T00:00:00Z", AccountKey: "0123456789abcdef"}); err != nil {
		t.Fatalf("write info: %v", err)
	}
	assertUserOnlyDACL(t, filepath.Join(accountDir, HubJSONName))
}

func TestWindowsNamedPipeSameUserVerification(t *testing.T) {
	accountKey := fmt.Sprintf("%016x", time.Now().UnixNano())
	accountDir := filepath.Join(t.TempDir(), accountKey)
	if err := PrepareAccountDir(accountDir); err != nil {
		t.Fatal(err)
	}
	endpoint, err := ResolveEndpoint(accountDir, accountKey)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(endpoint, `\\.\pipe\agentsbb-rc-hub-`) {
		t.Fatalf("endpoint=%q", endpoint)
	}
	ln, err := ListenHub(endpoint)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = ln.Close() }()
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
	var server Conn
	select {
	case err := <-acceptErr:
		t.Fatalf("accept: %v", err)
	case server = <-accepted:
	case <-time.After(3 * time.Second):
		t.Fatalf("accept timed out")
	}
	defer func() { _ = server.Close() }()
	writeErr := make(chan error, 1)
	go func() {
		_, err := client.Write([]byte("ping\n"))
		writeErr <- err
	}()
	if d, ok := server.(interface{ SetReadDeadline(time.Time) error }); ok {
		_ = d.SetReadDeadline(time.Now().Add(3 * time.Second))
	}
	buf := make([]byte, 5)
	n, err := server.Read(buf)
	if err != nil || string(buf[:n]) != "ping\n" {
		t.Fatalf("server read=%q err=%v", string(buf[:n]), err)
	}
	if err := <-writeErr; err != nil {
		t.Fatalf("client write: %v", err)
	}
}

func TestWindowsNamedPipeClientCheckFailsClosed(t *testing.T) {
	cases := []struct {
		name string
		pid  func(windows.Handle) (uint32, error)
		sid  func(uint32) (string, error)
	}{
		{"pid-error", func(windows.Handle) (uint32, error) { return 0, os.ErrInvalid }, processTokenUserSID},
		{"sid-error", pipeClientPID, func(uint32) (string, error) { return "", os.ErrPermission }},
		{"sid-mismatch", pipeClientPID, func(uint32) (string, error) { return "S-1-5-21-1-2-3-9999", nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			origPID, origSID := pipeClientPID, processTokenUserSID
			pipeClientPID, processTokenUserSID = tc.pid, tc.sid
			defer func() { pipeClientPID, processTokenUserSID = origPID, origSID }()

			endpoint := `\\.\pipe\agentsbb-rc-hub-testfail` + tc.name + itoaUint32(uint32(time.Now().UnixNano()&0xffff))
			logs := make(chan string, 4)
			ln, err := ListenHub(endpoint, func(format string, args ...any) {
				logs <- format
			})
			if err != nil {
				t.Fatalf("listen: %v", err)
			}
			defer func() { _ = ln.Close() }()

			accepted := make(chan Conn, 1)
			go func() {
				if c, err := ln.Accept(); err == nil {
					accepted <- c
				}
			}()
			client, err := DialHub(endpoint, 2*time.Second)
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			// The server must close the rejected connection; write/read should
			// fail or hit EOF rather than deliver data.
			if dc, ok := client.(interface{ SetWriteDeadline(time.Time) error }); ok {
				_ = dc.SetWriteDeadline(time.Now().Add(1 * time.Second))
			}
			_, werr := client.Write([]byte("x\n"))
			if werr == nil {
				if dc, ok := client.(interface{ SetReadDeadline(time.Time) error }); ok {
					_ = dc.SetReadDeadline(time.Now().Add(1 * time.Second))
				}
				buf := make([]byte, 1)
				if _, rerr := client.Read(buf); rerr == nil {
					t.Fatalf("rejected client still connected")
				}
			}
			_ = client.Close()
			select {
			case c := <-accepted:
				_ = c.Close()
				t.Fatalf("rejected client was accepted")
			case <-logs:
				// rejection logged
			case <-time.After(3 * time.Second):
				t.Fatalf("rejection not observed")
			}
		})
	}
}

func TestWindowsRejectsReplacedSymlinkDir(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if err := PrepareAccountDir(link); err == nil {
		t.Fatalf("PrepareAccountDir accepted a symlink")
	}
}
