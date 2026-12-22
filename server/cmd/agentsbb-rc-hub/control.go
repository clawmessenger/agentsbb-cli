package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/rchub"
)

const (
	controlDialTimeout  = 2 * time.Second
	controlReadTimeout  = 5 * time.Second
	controlStopTimeout  = 5 * time.Second
	controlPollInterval = 100 * time.Millisecond
)

func runStatus(args []string) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dir := fs.String("dir", "", "account directory")
	output := fs.String("output", "json", "output format (json)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || *dir == "" || *output != "json" {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	accountDir := filepath.Clean(*dir)
	if !accountKeyPattern.MatchString(filepath.Base(accountDir)) {
		fmt.Fprintln(os.Stderr, "rc-hub: --dir must end with the 16-hex accountKey")
		return 2
	}
	info, err := rchub.ReadHubInfo(accountDir)
	if err != nil {
		printJSON(map[string]any{"running": false})
		return 0
	}
	conn, err := rchub.DialHub(info.Endpoint, controlDialTimeout)
	if err != nil {
		printJSON(map[string]any{"running": false})
		return 0
	}
	defer func() { _ = conn.Close() }()
	token, err := rchub.ReadHubToken(accountDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "rc-hub: read hub.token: %v\n", err)
		return 1
	}
	resp, err := controlCall(conn, token, rchub.ControlOpStatus, controlReadTimeout)
	if err != nil {
		fmt.Fprintf(os.Stderr, "rc-hub: control status: %v\n", err)
		return 1
	}
	if errObj, ok := resp["error"].(map[string]any); ok {
		fmt.Fprintf(os.Stderr, "rc-hub: control status error: %v\n", errObj["code"])
		return 1
	}
	result, _ := resp["result"].(map[string]any)
	if result == nil {
		fmt.Fprintln(os.Stderr, "rc-hub: control status: missing result")
		return 1
	}
	printJSON(result)
	return 0
}

func runStop(args []string) int {
	fs := flag.NewFlagSet("stop", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dir := fs.String("dir", "", "account directory")
	all := fs.Bool("all", false, "stop every account hub under the hub root dir")
	hubDir := fs.String("hub-dir", "", "hub root directory (with --all)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || (*all && *dir != "") || (!*all && *dir == "") {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	if *all {
		root := rchub.ResolveHubRootDir(*hubDir)
		entries, err := os.ReadDir(root)
		if err != nil {
			return 0
		}
		for _, e := range entries {
			if !e.IsDir() || !accountKeyPattern.MatchString(e.Name()) {
				continue
			}
			if err := stopAccount(filepath.Join(root, e.Name())); err != nil {
				fmt.Fprintf(os.Stderr, "rc-hub: warning: stop %s: %v\n", e.Name(), err)
			}
		}
		return 0
	}
	accountDir := filepath.Clean(*dir)
	if !accountKeyPattern.MatchString(filepath.Base(accountDir)) {
		fmt.Fprintln(os.Stderr, "rc-hub: --dir must end with the 16-hex accountKey")
		return 2
	}
	if err := stopAccount(accountDir); err != nil {
		fmt.Fprintf(os.Stderr, "rc-hub: warning: %v\n", err)
	}
	return 0
}

// stopAccount asks the hub to shut down (idempotent when no hub is running).
func stopAccount(accountDir string) error {
	info, err := rchub.ReadHubInfo(accountDir)
	if err != nil {
		return nil // no running hub
	}
	token, err := rchub.ReadHubToken(accountDir)
	if err != nil {
		return fmt.Errorf("read hub.token: %w", err)
	}
	conn, err := rchub.DialHub(info.Endpoint, controlDialTimeout)
	if err != nil {
		return nil // hub already gone
	}
	resp, callErr := controlCall(conn, token, rchub.ControlOpShutdown, controlReadTimeout)
	_ = conn.Close()
	if callErr != nil {
		return fmt.Errorf("control shutdown: %w", callErr)
	}
	if errObj, ok := resp["error"].(map[string]any); ok {
		return fmt.Errorf("control shutdown rejected: %v", errObj["code"])
	}
	deadline := time.Now().Add(controlStopTimeout)
	for time.Now().Before(deadline) {
		if !rchub.HubLockHeld(accountDir) {
			return nil
		}
		time.Sleep(controlPollInterval)
	}
	return fmt.Errorf("hub did not exit within %s", controlStopTimeout)
}

func controlCall(conn rchub.Conn, token, op string, timeout time.Duration) (map[string]any, error) {
	line, err := json.Marshal(map[string]any{
		"id":     1,
		"method": rchub.MethodControl,
		"params": map[string]any{"auth": token, "op": op},
	})
	if err != nil {
		return nil, err
	}
	line = append(line, '\n')
	if d, ok := conn.(interface{ SetWriteDeadline(time.Time) error }); ok {
		_ = d.SetWriteDeadline(time.Now().Add(timeout))
	}
	if _, err := conn.Write(line); err != nil {
		return nil, err
	}
	return rchub.ReadControlResponse(conn, timeout)
}

func printJSON(v any) {
	enc, err := json.Marshal(v)
	if err != nil {
		return
	}
	fmt.Println(string(enc))
}
