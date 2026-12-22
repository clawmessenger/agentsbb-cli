//go:build windows

// KF 二开：opencode v1/v2 契约切换的 Windows 端到端测试。
//
// 官方 opencode_test.go 的 sh 假体在 Windows 上不可执行（基线失败），这里用
// 仓库现成的 HelperProcess 手法（仿 cursor_stdin_windows_test.go）：
//
//	Go → fake .cmd → powershell -File run-opencode.ps1 → 测试二进制（HelperProcess）
//
// HelperProcess 记录 argv/PWD、排干 stdin、吐出最小完成事件流；遇 --version
// 时输出注入的版本串（供 DetectVersion 探测）。
// 方案：docs/bugs/20261014-opencode-v2-compat-minimal-port.md Task B。

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	kfOcHelperEnv      = "XUANGENE_KF_OPENCODE_HELPER"
	kfOcHelperArgsFile = "KF_OPENCODE_ARGS_FILE"
	kfOcHelperPwdFile  = "KF_OPENCODE_PWD_FILE"
	kfOcHelperVersion  = "KF_OPENCODE_VERSION"
)

// TestKfOpencodeHelperProcess is not a test. Re-executed by the fake
// opencode.cmd below; inert unless the helper env var is set.
func TestKfOpencodeHelperProcess(t *testing.T) {
	if os.Getenv(kfOcHelperEnv) != "1" {
		t.Skip("helper process; only runs when re-executed by the fake opencode")
	}

	var forwarded []string
	for i, a := range os.Args {
		if a == "--" {
			forwarded = os.Args[i+1:]
			break
		}
	}
	if f := os.Getenv(kfOcHelperArgsFile); f != "" {
		if err := os.WriteFile(f, []byte(strings.Join(forwarded, "\n")), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "helper: write argv: %v\n", err)
			os.Exit(1)
		}
	}
	if f := os.Getenv(kfOcHelperPwdFile); f != "" {
		pwd, _ := os.Getwd()
		if err := os.WriteFile(f, []byte(pwd), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "helper: write pwd: %v\n", err)
			os.Exit(1)
		}
	}
	// 真 opencode 读 stdin 到 EOF；不读会与 daemon 的并发写入竞态出 EPIPE。
	_, _ = io.Copy(io.Discard, os.Stdin)

	// --version 探测：返回注入的版本串而非事件流
	for _, a := range forwarded {
		if a == "--version" {
			fmt.Println(os.Getenv(kfOcHelperVersion))
			os.Exit(0)
		}
	}

	fmt.Println(`{"type":"step_start","timestamp":1,"sessionID":"ses_fake","part":{"type":"step-start"}}`)
	fmt.Println(`{"type":"text","timestamp":2,"sessionID":"ses_fake","part":{"type":"text","text":"ok"}}`)
	fmt.Println(`{"type":"step_finish","timestamp":3,"sessionID":"ses_fake","part":{"type":"step-finish"}}`)
	os.Exit(0)
}

// kfOcFakeOpencode 落一个假 opencode（.cmd → powershell → 测试二进制），
// 并接管版本探测注入 + 清空缓存。返回 argv/PWD 记录文件路径。
func kfOcFakeOpencode(t *testing.T, version string) (argvFile, pwdFile string) {
	t.Helper()

	self, err := os.Executable()
	if err != nil {
		t.Fatalf("locate test binary: %v", err)
	}
	dir := t.TempDir()
	argvFile = filepath.Join(dir, "argv.txt")
	pwdFile = filepath.Join(dir, "pwd.txt")

	// 先落 ps1（.cmd 同目录），再落 .cmd（%~dp0 指向同目录）
	ps1 := fmt.Sprintf(""+
		"$env:%s = '1'\r\n"+
		"$env:%s = '%s'\r\n"+
		"$env:%s = '%s'\r\n"+
		"$env:%s = '%s'\r\n"+
		"& '%s' '-test.run=^TestKfOpencodeHelperProcess$' '--' $args\r\n"+
		"exit $LASTEXITCODE\r\n",
		kfOcHelperEnv,
		kfOcHelperArgsFile, argvFile,
		kfOcHelperPwdFile, pwdFile,
		kfOcHelperVersion, version,
		self)
	ps1Path := filepath.Join(dir, "run-opencode.ps1")
	if err := os.WriteFile(ps1Path, []byte(ps1), 0o644); err != nil {
		t.Fatalf("write ps1: %v", err)
	}
	cmdPath := filepath.Join(dir, "opencode.cmd")
	cmdContent := "@echo off\r\npowershell -NoProfile -ExecutionPolicy Bypass -File \"%~dp0run-opencode.ps1\" %*\r\n"
	if err := os.WriteFile(cmdPath, []byte(cmdContent), 0o644); err != nil {
		t.Fatalf("write cmd: %v", err)
	}

	// 接管版本探测（Execute 内部会探测 execPath 的版本）
	orig := opencodeDetectContractVersion
	t.Cleanup(func() { opencodeDetectContractVersion = orig })
	opencodeContractCache = sync.Map{}
	opencodeDetectContractVersion = func(ctx context.Context, execPath string) (string, error) {
		return version, nil
	}
	return argvFile, pwdFile
}

func kfOcReadArgs(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("helper never recorded argv: %v", err)
	}
	return strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
}

func kfOcHasAdjacent(args []string, flag, value string) bool {
	for i, a := range args {
		if a == flag && i+1 < len(args) && args[i+1] == value {
			return true
		}
	}
	return false
}

func kfOcRunBackend(t *testing.T, cmdPath string, opts ExecOptions) {
	t.Helper()
	backend, err := New("opencode", Config{ExecutablePath: cmdPath, Logger: slog.Default()})
	if err != nil {
		t.Fatalf("new opencode backend: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	session, err := backend.Execute(ctx, "prompt-ignored", opts)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	go func() {
		for range session.Messages {
		}
	}()
	result := <-session.Result
	if result.Status != "completed" {
		t.Fatalf("status = %q, want completed; error=%q", result.Status, result.Error)
	}
}

func TestKfOpencodeBackendV1KeepsLegacyFlags(t *testing.T) {
	argvFile, pwdFile := kfOcFakeOpencode(t, "opencode 1.17.7")

	workDir := t.TempDir()
	kfOcRunBackend(t, filepath.Join(filepath.Dir(argvFile), "opencode.cmd"), ExecOptions{
		Cwd:           workDir,
		Model:         "opencode/deepseek-v4",
		ThinkingLevel: "max",
		Timeout:       30 * time.Second,
	})

	args := kfOcReadArgs(t, argvFile)
	if !kfOcHasAdjacent(args, "--dir", workDir) {
		t.Errorf("v1 must keep --dir: %v", args)
	}
	if !kfOcHasAdjacent(args, "--variant", "max") {
		t.Errorf("v1 must keep --variant: %v", args)
	}
	if !containsString(args, "--dangerously-skip-permissions") {
		t.Errorf("v1 must keep --dangerously-skip-permissions: %v", args)
	}
	if !kfOcHasAdjacent(args, "--model", "opencode/deepseek-v4") {
		t.Errorf("v1 model untouched: %v", args)
	}
	gotPWD, _ := os.ReadFile(pwdFile)
	if strings.TrimSpace(string(gotPWD)) != workDir {
		t.Errorf("child PWD = %q, want %q", strings.TrimSpace(string(gotPWD)), workDir)
	}
}

func TestKfOpencodeBackendV2DropsRemovedFlags(t *testing.T) {
	argvFile, pwdFile := kfOcFakeOpencode(t, "opencode 2.0.28")

	workDir := t.TempDir()
	kfOcRunBackend(t, filepath.Join(filepath.Dir(argvFile), "opencode.cmd"), ExecOptions{
		Cwd:           workDir,
		Model:         "opencode/deepseek-v4",
		ThinkingLevel: "max",
		Timeout:       30 * time.Second,
	})

	args := kfOcReadArgs(t, argvFile)
	for _, gone := range []string{"--dir", "--variant", "--dangerously-skip-permissions"} {
		if containsString(args, gone) {
			t.Errorf("v2 must drop %s: %v", gone, args)
		}
	}
	if !containsString(args, "--auto") {
		t.Errorf("v2 must use --auto: %v", args)
	}
	// 档位折叠：--model provider/model#variant
	if !kfOcHasAdjacent(args, "--model", "opencode/deepseek-v4#max") {
		t.Errorf("v2 must fold thinking level into --model: %v", args)
	}
	// 锚定不丢：cmd.Dir + PWD 仍在
	if !kfOcHasAdjacent(args, "--format", "json") {
		t.Errorf("--format json must survive: %v", args)
	}
	gotPWD, _ := os.ReadFile(pwdFile)
	if strings.TrimSpace(string(gotPWD)) != workDir {
		t.Errorf("child PWD = %q, want %q (v2 anchors via cwd+PWD)", strings.TrimSpace(string(gotPWD)), workDir)
	}
}

func TestKfOpencodeBackendV2RejectsMCPEnvInjection(t *testing.T) {
	argvFile, _ := kfOcFakeOpencode(t, "opencode 2.0.28")

	backend, err := New("opencode", Config{
		ExecutablePath: filepath.Join(filepath.Dir(argvFile), "opencode.cmd"),
		Logger:         slog.Default(),
	})
	if err != nil {
		t.Fatalf("new opencode backend: %v", err)
	}
	_, err = backend.Execute(context.Background(), "prompt", ExecOptions{
		Timeout:   30 * time.Second,
		McpConfig: json.RawMessage(`{"mcpServers":{"x":{"type":"remote","url":"http://localhost:1"}}}`),
	})
	if !errors.Is(err, ErrOpenCodeV2MCPUnsupported) {
		t.Fatalf("v2 + mcp_config should be rejected with ErrOpenCodeV2MCPUnsupported, got %v", err)
	}
}
