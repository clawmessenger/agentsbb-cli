package agentrun

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestResolveWindowsShimAndBuildInvocation(t *testing.T) {
	dir := t.TempDir()
	exeTarget := filepath.Join(dir, "cli.exe")
	writeTestFile(t, exeTarget, "fake")
	exeShim := filepath.Join(dir, "pkg.cmd")
	writeTestFile(t, exeShim, "@ECHO off\r\nGOTO start\r\n:start\r\nSETLOCAL\r\n\"%dp0%\\cli.exe\"   %*")
	got, ok := ResolveWindowsShim(exeShim)
	if !ok || got.File != exeTarget || len(got.PrefixArgs) != 0 {
		t.Fatalf("exe shim = %+v %v", got, ok)
	}

	nodeExe := filepath.Join(dir, "node.exe")
	writeTestFile(t, nodeExe, "fake")
	mjsTarget := filepath.Join(dir, "node_modules", "oc", "openclaw.mjs")
	writeTestFile(t, mjsTarget, "fake")
	mjsShim := filepath.Join(dir, "openclaw.cmd")
	writeTestFile(t, mjsShim, "endLocal & goto #_undefined_# 2>NUL || title %COMSPEC% & \"%_prog%\"  \"%dp0%\\node_modules\\oc\\openclaw.mjs\" %*")
	got, ok = ResolveWindowsShim(mjsShim)
	if !ok || got.File != nodeExe || len(got.PrefixArgs) != 1 || got.PrefixArgs[0] != mjsTarget {
		t.Fatalf("mjs shim = %+v %v", got, ok)
	}

	broken := filepath.Join(dir, "broken.cmd")
	writeTestFile(t, broken, "\"%dp0%\\node_modules\\nope\\gone.exe\" %*")
	if _, ok := ResolveWindowsShim(broken); ok {
		t.Fatal("broken shim should not resolve")
	}
	weird := filepath.Join(dir, "weird.cmd")
	writeTestFile(t, weird, "@ECHO off\r\necho hello\r\n")
	if _, ok := ResolveWindowsShim(weird); ok {
		t.Fatal("non-npm shim should not resolve")
	}

	if runtime.GOOS == "windows" {
		inv := BuildSpawnInvocation(exeShim, []string{"run", "line1\nline2"})
		if inv.File != exeTarget || strings.Join(inv.Args, "|") != "run|line1\nline2" {
			t.Fatalf("resolved invocation = %+v", inv)
		}
		unresolvable := BuildSpawnInvocation(weird, []string{"run", "line1\nline2"})
		if unresolvable.File != "cmd.exe" || len(unresolvable.Args) < 4 {
			t.Fatalf("cmd invocation = %+v", unresolvable)
		}
		for _, arg := range unresolvable.Args {
			if strings.ContainsAny(arg, "\r\n") {
				t.Fatalf("newline leaked into cmd args: %q", arg)
			}
		}
	}
	direct := BuildSpawnInvocation("/bin/agent", []string{"a"})
	if direct.File != "/bin/agent" || len(direct.Args) != 1 || direct.Args[0] != "a" {
		t.Fatalf("direct invocation = %+v", direct)
	}
}

func TestAgentRunHelperProcess(t *testing.T) {
	if os.Getenv("AGENTRUN_HELPER") != "1" {
		return
	}
	switch os.Getenv("AGENTRUN_MODE") {
	case "echo":
		fmt.Fprintln(os.Stdout, os.Getenv("AGENTRUN_OUT"))
		os.Exit(0)
	case "env":
		fmt.Fprint(os.Stdout, os.Getenv("AGENTRUN_CUSTOM_ENV"))
		os.Exit(0)
	case "stderr-only":
		fmt.Fprint(os.Stderr, "provider model\nquukk glm-5.2\n")
		os.Exit(0)
	case "stderr-noise":
		fmt.Fprintln(os.Stderr, "noise line")
		fmt.Fprintln(os.Stdout, "done")
		os.Exit(0)
	case "fail":
		fmt.Fprint(os.Stderr, "boom")
		os.Exit(7)
	case "stop-when":
		fmt.Fprintln(os.Stdout, "{\"v\":1,\"type\":\"models\",\"done\":true}")
		select {}
	case "sleep":
		time.Sleep(3 * time.Second)
		fmt.Fprintln(os.Stdout, "late")
		os.Exit(0)
	case "big":
		fmt.Fprint(os.Stdout, strings.Repeat("a", 5000))
		os.Exit(0)
	default:
		os.Exit(2)
	}
}

func helperCommand(mode string, extraEnv ...string) CommandHelper {
	return CommandHelper{mode: mode, extraEnv: extraEnv}
}

type CommandHelper struct {
	mode     string
	extraEnv []string
}

func (h CommandHelper) options(t *testing.T, timeout time.Duration) RunAgentCommandOptions {
	t.Helper()
	env := append(os.Environ(), "AGENTRUN_HELPER=1", "AGENTRUN_MODE="+h.mode)
	env = append(env, h.extraEnv...)
	return RunAgentCommandOptions{
		ExecPath: os.Args[0],
		Argv:     []string{"-test.run=^TestAgentRunHelperProcess$"},
		Timeout:  timeout,
		Env:      env,
	}
}

func TestRunAgentCommandBasics(t *testing.T) {
	out, err := RunAgentCommand(context.Background(), helperCommand("echo", "AGENTRUN_OUT=hello").options(t, 5*time.Second))
	if err != nil || strings.TrimSpace(out) != "hello" {
		t.Fatalf("echo = %q, %v", out, err)
	}
	out, err = RunAgentCommand(context.Background(), helperCommand("env", "AGENTRUN_CUSTOM_ENV=propagated").options(t, 5*time.Second))
	if err != nil || out != "propagated" {
		t.Fatalf("env = %q, %v", out, err)
	}
	out, err = RunAgentCommand(context.Background(), helperCommand("stderr-only").options(t, 5*time.Second))
	if err != nil || !strings.Contains(out, "quukk glm-5.2") {
		t.Fatalf("stderr fallback = %q, %v", out, err)
	}
	out, err = RunAgentCommand(context.Background(), helperCommand("stderr-noise").options(t, 5*time.Second))
	if err != nil || strings.TrimSpace(out) != "done" {
		t.Fatalf("stdout with stderr noise = %q, %v", out, err)
	}
}

func TestRunAgentCommandFailureAndLimits(t *testing.T) {
	_, err := RunAgentCommand(context.Background(), helperCommand("fail").options(t, 5*time.Second))
	if err == nil || !strings.Contains(err.Error(), "code 7") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("failure error = %v", err)
	}
	opts := helperCommand("big").options(t, 5*time.Second)
	opts.MaxOutputBytes = 100
	out, err := RunAgentCommand(context.Background(), opts)
	if err != nil || len(out) != 100 {
		t.Fatalf("truncated output len=%d err=%v", len(out), err)
	}
	opts = helperCommand("sleep").options(t, 100*time.Millisecond)
	start := time.Now()
	_, err = RunAgentCommand(context.Background(), opts)
	if err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("timeout error = %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("timeout took too long: %s", time.Since(start))
	}
}

func TestRunAgentCommandStopWhenResolvesEarly(t *testing.T) {
	opts := helperCommand("stop-when").options(t, 30*time.Second)
	opts.StopWhen = func(partial string) bool { return strings.Contains(partial, "\"done\":true") }
	start := time.Now()
	out, err := RunAgentCommand(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "\"done\":true") {
		t.Fatalf("out = %q", out)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("stopWhen waited for exit: %s", elapsed)
	}
}
