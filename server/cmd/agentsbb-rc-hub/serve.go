package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/rchub"
)

var accountKeyPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)

func runServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dir := fs.String("dir", "", "account directory")
	bridgePath := fs.String("bridge-path", "", "path to the RongCloud bridge executable")
	idleTimeout := fs.Duration("idle-timeout", rchub.IdleTimeout, "exit after no clients for this long; 0 keeps running")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	if *idleTimeout < 0 {
		fmt.Fprintln(os.Stderr, "rc-hub: --idle-timeout must be >= 0")
		return 2
	}
	accountDir := filepath.Clean(*dir)
	if *dir == "" || accountDir == "." || accountDir == string(filepath.Separator) {
		fmt.Fprintln(os.Stderr, "rc-hub: serve requires --dir <account-dir>")
		return 2
	}
	accountKey := filepath.Base(accountDir)
	if !accountKeyPattern.MatchString(accountKey) {
		fmt.Fprintf(os.Stderr, "rc-hub: --dir accountKey %q is not 16 lowercase hex chars\n", accountKey)
		return 2
	}
	resolvedBridge, err := resolveBridgePath(*bridgePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "rc-hub: %v\n", err)
		return 2
	}

	if err := rchub.PrepareAccountDir(accountDir); err != nil {
		fmt.Fprintf(os.Stderr, "rc-hub: account dir: %v\n", err)
		return 1
	}
	lock, err := rchub.AcquireHubLock(accountDir)
	if err != nil {
		if errors.Is(err, rchub.ErrLockHeld) {
			fmt.Fprintln(os.Stderr, "rc-hub: hub_busy: another hub already holds hub.lock")
			return 3
		}
		fmt.Fprintf(os.Stderr, "rc-hub: lock: %v\n", err)
		return 1
	}
	defer func() { _ = lock.Release() }()

	logger, err := newHubLogger(accountDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "rc-hub: open log: %v\n", err)
		return 1
	}
	defer logger.Close()
	logf := logger.Logf

	token, err := rchub.GenerateHubToken()
	if err != nil {
		logf("token generation failed: %v", err)
		return 1
	}
	if err := rchub.WriteHubToken(accountDir, token); err != nil {
		logf("write hub.token failed: %v", err)
		return 1
	}
	endpoint, err := rchub.ResolveEndpoint(accountDir, accountKey)
	if err != nil {
		logf("resolve endpoint failed: %v", err)
		return 1
	}
	listener, err := rchub.ListenHub(endpoint, logf)
	if err != nil {
		logf("listen failed: %v", err)
		return 1
	}

	exe, _ := os.Executable()
	startedAt := time.Now().UTC()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var shutdownOnce sync.Once
	requestShutdown := func() {
		shutdownOnce.Do(func() {
			logf("hub shutting down")
			cancel()
		})
	}

	sup := newBridgeSupervisor(ctx, resolvedBridge, logf, nil)
	var hub *rchub.Hub
	sup.onRestart = func() {
		if hub != nil {
			hub.NoteBridgeRestart()
		}
	}

	hub = rchub.New(rchub.Config{
		AccountKey: accountKey,
		HubToken:   token,
		HubVersion: version,
		Endpoint:   endpoint,
		Executable: exe,
		PID:        os.Getpid(),
		StartedAt:  startedAt,
		Logf:       logf,
		OnShutdown: requestShutdown,
	}, sup)

	info := rchub.HubInfo{
		ProtocolVersion: rchub.ProtocolVersion,
		HubVersion:      version,
		PID:             os.Getpid(),
		Endpoint:        endpoint,
		StartedAt:       startedAt.Format(time.RFC3339Nano),
		AccountKey:      accountKey,
	}
	if err := rchub.WriteHubInfo(accountDir, info); err != nil {
		logf("write hub.json failed: %v", err)
		_ = listener.Close()
		sup.Close()
		hub.Close()
		_ = rchub.RemoveEndpoint(endpoint)
		return 1
	}
	logf("hub started version=%s pid=%d accountKey=%s endpoint=%s", version, os.Getpid(), accountKey, endpoint)

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	go func() {
		select {
		case <-signals:
			requestShutdown()
		case <-ctx.Done():
		}
	}()

	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go hub.ServeConn(conn)
		}
	}()

	if *idleTimeout > 0 {
		go idleWatch(ctx, hub, *idleTimeout, requestShutdown)
	}

	<-ctx.Done()

	_ = listener.Close()
	hub.Close()
	sup.Close()
	_ = rchub.RemoveEndpoint(endpoint)
	_ = rchub.RemoveFileIfExists(filepath.Join(accountDir, rchub.HubJSONName))
	if !waitAcceptLoop(acceptDone, time.Second) {
		logf("accept loop still blocked after 1s; exiting")
	}
	logf("hub stopped")
	return 0
}

// waitAcceptLoop waits for the accept loop to exit, bounded so a listener
// Accept stuck inside go-winio (Close/Accept race) cannot block hub exit; the
// process exiting releases the listener handle anyway.
func waitAcceptLoop(acceptDone <-chan struct{}, timeout time.Duration) bool {
	select {
	case <-acceptDone:
		return true
	case <-time.After(timeout):
		return false
	}
}

// idleWatch cancels the hub once no authenticated or pending client has been
// connected for the whole idle window.
func idleWatch(ctx context.Context, hub *rchub.Hub, timeout time.Duration, stop func()) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.Now().Add(timeout)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if n := hubClientCount(hub); n > 0 {
				deadline = time.Now().Add(timeout)
				continue
			}
			if !time.Now().Before(deadline) {
				stop()
				return
			}
		}
	}
}

func hubClientCount(hub *rchub.Hub) int {
	return len(hub.Status().Clients)
}

// resolveBridgePath applies the protocol precedence: explicit --bridge-path,
// then a bridge beside this executable, then PATH.
func resolveBridgePath(explicit string) (string, error) {
	if explicit != "" {
		fi, err := os.Stat(explicit)
		if err != nil || fi.IsDir() {
			return "", fmt.Errorf("bridge executable not found: %s", explicit)
		}
		if runtime.GOOS != "windows" && fi.Mode().Perm()&0o111 == 0 {
			return "", fmt.Errorf("bridge not executable: %s", explicit)
		}
		return explicit, nil
	}
	name := "agentsbb-rongcloud-bridge"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if exe, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(exe), name)
		if fi, err := os.Stat(candidate); err == nil && !fi.IsDir() &&
			(runtime.GOOS == "windows" || fi.Mode().Perm()&0o111 != 0) {
			return candidate, nil
		}
	}
	found, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("bridge executable not found (use --bridge-path): %s", name)
	}
	return found, nil
}
