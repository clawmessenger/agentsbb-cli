package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/xuangene/xuangene/server/internal/shellguard"
)

type KfShellTaskSpec struct {
	TaskID           string
	RunID            string
	NodeID           string
	Command          string
	Shell            string
	Cwd              string
	Env              map[string]string
	TimeoutSeconds   int
	InputAttachments []KfShellTaskAttachment
	TriggerEvent     string
	Text             string
}

type KfShellTaskAttachment struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	LocalPath string `json:"local_path"`
}

type KfShellTaskExecutionResult struct {
	Status      string
	ExitCode    int
	Stdout      string
	Stderr      string
	Error       string
	OutputData  string
	OutputFiles []KfShellTaskOutputFile
}

type KfShellTaskOutputFile struct {
	Name         string `json:"name"`
	AttachmentID string `json:"attachment_id"`
}

func readShellTaskOutputJSON(workDir string, logger *slog.Logger) string {
	data, err := os.ReadFile(filepath.Join(workDir, "output.json"))
	if err != nil {
		return ""
	}
	hasBOM := len(data) >= 3 && data[0] == 0xEF && data[1] == 0xBB && data[2] == 0xBF
	// Strip UTF-8 BOM if present (PowerShell Out-File -Encoding utf8 writes one).
	if hasBOM {
		data = data[3:]
	}
	// PowerShell ConvertTo-Json can emit non-standard JSON values such as
	// Infinity, -Infinity, or NaN. These are valid JavaScript literals but
	// invalid JSON, so json.RawMessage will fail to marshal them. Try to
	// sanitize the known cases before giving up, so other fields are preserved.
	if !json.Valid(data) {
		sanitized := sanitizePowerShellJSON(data)
		if json.Valid(sanitized) {
			if logger != nil {
				logger.Warn("output.json had non-standard numeric literals, sanitized Infinity/NaN to null",
					"len", len(data),
					"has_bom", hasBOM,
				)
			}
			return string(sanitized)
		}
		if logger != nil {
			logger.Warn("output.json is not valid JSON, discarding OutputData",
				"len", len(data),
				"has_bom", hasBOM,
				"prefix", truncateString(string(data), 200),
			)
		}
		return ""
	}
	if logger != nil {
		logger.Info("output.json read",
			"len", len(data),
			"has_bom", hasBOM,
			"prefix", truncateString(string(data), 200),
		)
	}
	return string(data)
}

func truncateString(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

// nonStandardNumberRe matches Infinity, -Infinity, and NaN literals that
// PowerShell ConvertTo-Json emits for IEEE 754 special float values.
// These are valid JavaScript literals but invalid JSON.
//
// IMPORTANT: This is position-aware to avoid corrupting string values.
// It matches Infinity/NaN only when preceded by a JSON value-position
// context (after ":", "[", or "," with optional whitespace). A bare
// "Infinity" inside a string (e.g. {"name":"Infinity"}) is NOT matched
// because the character before Infinity would be a quote, not a value
// separator.
var nonStandardNumberRe = regexp.MustCompile(`(?i)(:\s*|\[\s*|,\s*)(-?Infinity|NaN)`)

// sanitizePowerShellJSON replaces non-standard JSON numeric literals
// (Infinity, -Infinity, NaN) with null so the rest of the document can
// be preserved. This is a targeted fix for PowerShell ConvertTo-Json output.
func sanitizePowerShellJSON(data []byte) []byte {
	return nonStandardNumberRe.ReplaceAll(data, []byte("${1}null"))
}

func (d *Daemon) ExecuteKfShellTask(ctx context.Context, runtimeID string, spec KfShellTaskSpec) KfShellTaskExecutionResult {
	logger := d.logger.With("task_id", spec.TaskID, "shell_task", true)

	if _, err := shellguard.ValidateNoDangerousCommands(spec.Command, shellguard.ShellSecurityLevelStrict); err != nil {
		return KfShellTaskExecutionResult{Status: "failed", Error: err.Error()}
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return KfShellTaskExecutionResult{Status: "failed", Error: fmt.Sprintf("home dir: %v", err)}
	}
	baseDir := filepath.Join(home, ".kf", "workflow-shell")
	workDir := filepath.Join(baseDir, spec.TaskID)
	inputsDir := filepath.Join(workDir, "inputs")
	outputsDir := filepath.Join(workDir, "outputs")

	if err := os.MkdirAll(inputsDir, 0o755); err != nil {
		return KfShellTaskExecutionResult{Status: "failed", Error: fmt.Sprintf("mkdir inputs: %v", err)}
	}
	if err := os.MkdirAll(outputsDir, 0o755); err != nil {
		return KfShellTaskExecutionResult{Status: "failed", Error: fmt.Sprintf("mkdir outputs: %v", err)}
	}

	// 写入 input.json
	inputPayload := map[string]any{
		"trigger_event": spec.TriggerEvent,
		"text":          spec.Text,
		"variables":     spec.Env,
		"attachments":   spec.InputAttachments,
	}
	inputJSON, err := json.Marshal(inputPayload)
	if err != nil {
		logger.Warn("failed to marshal input.json", "error", err)
	} else {
		inputPath := filepath.Join(workDir, "input.json")
		if err := os.WriteFile(inputPath, inputJSON, 0o644); err != nil {
			logger.Warn("failed to write input.json", "error", err)
		} else {
			logger.Info("input.json written", "path", inputPath)
		}
	}

	for _, att := range spec.InputAttachments {
		logger.Info("downloading input attachment", "name", att.Name, "local_path", att.LocalPath)
		data, err := d.client.DownloadShellTaskAttachment(ctx, att.ID)
		if err != nil {
			return KfShellTaskExecutionResult{Status: "failed", Error: fmt.Sprintf("download attachment %s: %v", att.Name, err)}
		}
		localPath := filepath.Join(inputsDir, att.LocalPath)
		if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
			return KfShellTaskExecutionResult{Status: "failed", Error: fmt.Sprintf("mkdir for attachment %s: %v", att.Name, err)}
		}
		if err := os.WriteFile(localPath, data, 0o644); err != nil {
			return KfShellTaskExecutionResult{Status: "failed", Error: fmt.Sprintf("write attachment %s: %v", att.Name, err)}
		}
		logger.Info("input attachment saved", "name", att.Name, "path", localPath, "size", len(data))
	}

	scriptName := "script.sh"
	if isWindowsShell(spec.Shell) {
		scriptName = "script.ps1"
	}
	scriptPath := filepath.Join(workDir, scriptName)
	scriptContent := []byte(spec.Command)
	if isWindowsShell(spec.Shell) {
		// PowerShell 5.1 reads BOM-less .ps1 files as the system ANSI code page
		// (GBK/CP936 on Chinese Windows), corrupting UTF-8 Chinese characters.
		// Prepend a UTF-8 BOM so PowerShell decodes the script as UTF-8.
		scriptContent = append([]byte{0xEF, 0xBB, 0xBF}, scriptContent...)
	}
	if err := os.WriteFile(scriptPath, scriptContent, 0o644); err != nil {
		return KfShellTaskExecutionResult{Status: "failed", Error: fmt.Sprintf("write script: %v", err)}
	}

	shell, args := resolveShellArgs(spec.Shell, scriptPath)

	timeout := time.Duration(spec.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(execCtx, shell, args...)
	if spec.Cwd != "" {
		cmd.Dir = spec.Cwd
	} else {
		cmd.Dir = workDir
	}
	cmd.Env = os.Environ()
	cmd.Env = append(cmd.Env,
		fmt.Sprintf("KF_WORKDIR=%s", workDir),
		fmt.Sprintf("KF_INPUTS_DIR=%s", inputsDir),
		fmt.Sprintf("KF_OUTPUTS_DIR=%s", outputsDir),
		fmt.Sprintf("KF_SCRIPT_PATH=%s", scriptPath),
	)
	for k, v := range spec.Env {
		cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%s", k, v))
	}

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return KfShellTaskExecutionResult{Status: "failed", Error: fmt.Sprintf("stdout pipe: %v", err)}
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return KfShellTaskExecutionResult{Status: "failed", Error: fmt.Sprintf("stderr pipe: %v", err)}
	}

	logger.Info("executing shell task",
		"shell", shell,
		"cwd", cmd.Dir,
		"timeout", timeout,
		"workdir", workDir,
		"command_len", len(spec.Command))

	if err := cmd.Start(); err != nil {
		return KfShellTaskExecutionResult{Status: "failed", Error: fmt.Sprintf("start: %v", err)}
	}

	outBytes, _ := io.ReadAll(stdoutPipe)
	errBytes, _ := io.ReadAll(stderrPipe)

	exitErr := cmd.Wait()
	exitCode := 0
	if exitErr != nil {
		if exit, ok := exitErr.(*exec.ExitError); ok {
			exitCode = exit.ExitCode()
		} else {
			exitCode = -1
		}
	}
	if execCtx.Err() == context.DeadlineExceeded {
		return KfShellTaskExecutionResult{Status: "failed", Error: fmt.Sprintf("timeout after %s", timeout)}
	}

	status := "completed"
	if exitCode != 0 {
		status = "failed"
	}

	outputFiles := d.uploadOutputFiles(ctx, logger, runtimeID, spec.TaskID, outputsDir)

	outputData := readShellTaskOutputJSON(workDir, logger)

	if rmErr := os.RemoveAll(workDir); rmErr != nil {
		logger.Warn("failed to clean up shell task work dir", "error", rmErr, "path", workDir)
	}

	result := KfShellTaskExecutionResult{
		Status:      status,
		ExitCode:    exitCode,
		Stdout:      string(outBytes),
		Stderr:      string(errBytes),
		OutputData:  outputData,
		OutputFiles: outputFiles,
	}

	logger.Info("shell task execution finished",
		"status", result.Status,
		"exit_code", result.ExitCode,
		"stdout_len", len(result.Stdout),
		"stderr_len", len(result.Stderr),
		"output_files", len(result.OutputFiles))

	return result
}

func isWindowsShell(shell string) bool {
	s := strings.ToLower(shell)
	return s == "powershell" || s == "cmd" || (s == "" && runtime.GOOS == "windows")
}

func resolveShellArgs(shell, scriptPath string) (string, []string) {
	s := strings.ToLower(shell)
	switch s {
	case "powershell":
		cmd := fmt.Sprintf(
			"[Console]::OutputEncoding = [System.Text.Encoding]::UTF8; "+
				"$OutputEncoding = [System.Text.Encoding]::UTF8; "+
				"$PSDefaultParameterValues['Out-File:Encoding'] = 'utf8'; "+
				"$PSDefaultParameterValues['Set-Content:Encoding'] = 'utf8'; "+
				"$PSDefaultParameterValues['Add-Content:Encoding'] = 'utf8'; "+
				"& '%s'",
			scriptPath,
		)
		return "powershell", []string{"-NoLogo", "-ExecutionPolicy", "Bypass", "-Command", cmd}
	case "cmd":
		return "cmd", []string{"/c", scriptPath}
	case "bash":
		return "bash", []string{scriptPath}
	case "sh":
		return "sh", []string{scriptPath}
	default:
		if runtime.GOOS == "windows" {
			cmd := fmt.Sprintf(
				"[Console]::OutputEncoding = [System.Text.Encoding]::UTF8; "+
					"$OutputEncoding = [System.Text.Encoding]::UTF8; "+
					"$PSDefaultParameterValues['Out-File:Encoding'] = 'utf8'; "+
					"$PSDefaultParameterValues['Set-Content:Encoding'] = 'utf8'; "+
					"$PSDefaultParameterValues['Add-Content:Encoding'] = 'utf8'; "+
					"& '%s'",
				scriptPath,
			)
			return "powershell", []string{"-ExecutionPolicy", "Bypass", "-Command", cmd}
		}
		return "bash", []string{scriptPath}
	}
}

func (d *Daemon) uploadOutputFiles(ctx context.Context, logger *slog.Logger, runtimeID, taskID, outputsDir string) []KfShellTaskOutputFile {
	entries, err := os.ReadDir(outputsDir)
	if err != nil {
		logger.Warn("failed to read output dir", "error", err, "path", outputsDir)
		return nil
	}
	var result []KfShellTaskOutputFile
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(outputsDir, entry.Name()))
		if err != nil {
			logger.Warn("failed to read output file", "error", err, "name", entry.Name())
			continue
		}
		attachmentID, err := d.client.UploadShellTaskAttachment(ctx, taskID, data, entry.Name())
		if err != nil {
			logger.Warn("failed to upload output file", "error", err, "name", entry.Name())
			continue
		}
		result = append(result, KfShellTaskOutputFile{Name: entry.Name(), AttachmentID: attachmentID})
	}
	return result
}
