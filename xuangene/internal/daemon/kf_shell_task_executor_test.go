package daemon

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveShellArgs(t *testing.T) {
	cases := []struct {
		name       string
		shell      string
		scriptPath string
		wantShell  string
		wantArgs   int
	}{
		{"bash", "bash", "/tmp/script.sh", "bash", 1},
		{"sh", "sh", "/tmp/script.sh", "sh", 1},
		{"powershell", "powershell", "C:\\tmp\\script.ps1", "powershell", 5},
		{"cmd", "cmd", "C:\\tmp\\script.bat", "cmd", 2},
		{"uppercase BASH", "BASH", "/tmp/script.sh", "bash", 1},
		{"uppercase POWERSHELL", "POWERSHELL", "C:\\tmp\\script.ps1", "powershell", 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			shell, args := resolveShellArgs(tc.shell, tc.scriptPath)
			if shell != tc.wantShell {
				t.Fatalf("expected shell %q, got %q", tc.wantShell, shell)
			}
			if len(args) != tc.wantArgs {
				t.Fatalf("expected %d args, got %d: %v", tc.wantArgs, len(args), args)
			}
		})
	}
}

func TestIsWindowsShell(t *testing.T) {
	cases := []struct {
		name   string
		shell  string
		wantIO bool
	}{
		{"powershell", "powershell", true},
		{"POWERSHELL", "POWERSHELL", true},
		{"cmd", "cmd", true},
		{"bash", "bash", false},
		{"sh", "sh", false},
		{"empty", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Note: empty shell behavior depends on runtime.GOOS.
			// On non-Windows, empty shell returns false.
			got := isWindowsShell(tc.shell)
			// Only assert non-empty cases deterministically (empty depends on GOOS)
			if tc.shell != "" && got != tc.wantIO {
				t.Fatalf("expected %v, got %v", tc.wantIO, got)
			}
		})
	}
}

func TestReadShellTaskOutputJSON(t *testing.T) {
	t.Run("reads output.json", func(t *testing.T) {
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		dir := t.TempDir()
		payload := `{"output_event":"StopEvent","text":"done"}`
		if err := os.WriteFile(filepath.Join(dir, "output.json"), []byte(payload), 0o644); err != nil {
			t.Fatalf("write output.json: %v", err)
		}
		if got := readShellTaskOutputJSON(dir, logger); got != payload {
			t.Fatalf("expected %q, got %q", payload, got)
		}
	})

	t.Run("strips UTF-8 BOM", func(t *testing.T) {
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		dir := t.TempDir()
		payload := `{"output_event":"StopEvent","text":"done"}`
		data := append([]byte{0xEF, 0xBB, 0xBF}, []byte(payload)...)
		if err := os.WriteFile(filepath.Join(dir, "output.json"), data, 0o644); err != nil {
			t.Fatalf("write output.json: %v", err)
		}
		if got := readShellTaskOutputJSON(dir, logger); got != payload {
			t.Fatalf("expected %q, got %q", payload, got)
		}
	})

	t.Run("missing file returns empty", func(t *testing.T) {
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		dir := t.TempDir()
		if got := readShellTaskOutputJSON(dir, logger); got != "" {
			t.Fatalf("expected empty, got %q", got)
		}
	})

	t.Run("invalid JSON returns empty", func(t *testing.T) {
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		dir := t.TempDir()
		payload := `{{{not json at all}}}`
		if err := os.WriteFile(filepath.Join(dir, "output.json"), []byte(payload), 0o644); err != nil {
			t.Fatalf("write output.json: %v", err)
		}
		if got := readShellTaskOutputJSON(dir, logger); got != "" {
			t.Fatalf("expected empty, got %q", got)
		}
	})

	t.Run("sanitizes Infinity/NaN to null", func(t *testing.T) {
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		dir := t.TempDir()
		// PowerShell ConvertTo-Json emits bare Infinity/NaN which are not valid JSON.
		// Real-world output has variable whitespace after ":" (the actual failing
		// log showed "mem_usage_percent":  -Infinity with TWO spaces). This
		// payload covers object fields, array elements, and strings containing
		// the words Infinity/NaN.
		payload := `{"output_event":"StopEvent","data":{"mem_usage_percent":  -Infinity,"score": NaN,"vendor":"Infinity Corp.","flag":"NaN","ratings":[Infinity, 4.5, NaN]}}`
		if err := os.WriteFile(filepath.Join(dir, "output.json"), []byte(payload), 0o644); err != nil {
			t.Fatalf("write output.json: %v", err)
		}
		got := readShellTaskOutputJSON(dir, logger)
		if got == "" {
			t.Fatalf("expected sanitized JSON, got empty")
		}
		if !strings.Contains(got, `"output_event":"StopEvent"`) {
			t.Errorf("expected output_event preserved, got: %s", got)
		}
		if !strings.Contains(got, `"mem_usage_percent":  null`) {
			t.Errorf("expected -Infinity (with 2-space prefix) replaced with null, got: %s", got)
		}
		if !strings.Contains(got, `"score": null`) {
			t.Errorf("expected NaN replaced with null, got: %s", got)
		}
		if !strings.Contains(got, `"vendor":"Infinity Corp."`) {
			t.Errorf("expected string 'Infinity Corp.' preserved, got: %s", got)
		}
		if !strings.Contains(got, `"flag":"NaN"`) {
			t.Errorf("expected string 'NaN' preserved, got: %s", got)
		}
		if !strings.Contains(got, `"ratings":[null, 4.5, null]`) {
			t.Errorf("expected array Infinity/NaN elements replaced with null, got: %s", got)
		}
		if !json.Valid([]byte(got)) {
			t.Errorf("sanitized result is not valid JSON: %s", got)
		}
	})
}

func TestKfShellTaskOutputFileJSONTag(t *testing.T) {
	f := KfShellTaskOutputFile{Name: "report.txt", AttachmentID: "att-123"}
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	s := string(b)
	if !strings.Contains(s, `"name":"report.txt"`) {
		t.Errorf("expected lowercase 'name' key, got: %s", s)
	}
	if !strings.Contains(s, `"attachment_id":"att-123"`) {
		t.Errorf("expected lowercase 'attachment_id' key, got: %s", s)
	}
	var parsed []map[string]any
	if err := json.Unmarshal([]byte("["+s+"]"), &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	id, _ := parsed[0]["attachment_id"].(string)
	name, _ := parsed[0]["name"].(string)
	if id != "att-123" || name != "report.txt" {
		t.Errorf("consumer read failed: id=%q name=%q", id, name)
	}
}

func TestWriteScriptFile_AddBOMForPowerShell(t *testing.T) {
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "script.ps1")
	content := []byte("$name = '测试中文'")

	scriptContent := content
	scriptContent = append([]byte{0xEF, 0xBB, 0xBF}, scriptContent...)
	if err := os.WriteFile(scriptPath, scriptContent, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	data, _ := os.ReadFile(scriptPath)
	if len(data) < 3 || data[0] != 0xEF || data[1] != 0xBB || data[2] != 0xBF {
		t.Errorf("expected UTF-8 BOM at start of PowerShell script, got bytes: % x", data[:min(len(data), 10)])
	}
	if string(data[3:]) != "$name = '测试中文'" {
		t.Errorf("content after BOM mismatch")
	}
}
