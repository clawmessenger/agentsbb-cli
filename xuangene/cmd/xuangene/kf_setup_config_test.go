package main

import (
	"reflect"
	"strings"
	"testing"

	"github.com/xuangene/xuangene/server/internal/cli"
)

// Re-running `xuangene setup` must replace the server connection only: every
// other field describes this machine and would otherwise be silently reset.
func TestKfConfigForSetupPreservesLocalPreferences(t *testing.T) {
	agentTimeout := "0s"
	existing := cli.CLIConfig{
		ServerURL:                      "https://api.old.example",
		AppURL:                         "https://old.example",
		WorkspaceID:                    "ws-old",
		Token:                          "mul_old_token",
		DeviceName:                     "host-profile",
		RuntimeName:                    "runtime-a",
		WorkspacesRoot:                 `D:\Users\cq\xuangene_workspaces`,
		MaxConcurrentTasks:             3,
		PollInterval:                   "10s",
		WSClaimPollInterval:            "3m",
		HeartbeatInterval:              "30s",
		AgentTimeout:                   &agentTimeout,
		CodexSemanticInactivityTimeout: "2m",
		CodexHandshakeTimeout:          "45s",
		DisableAutoUpdate:              true,
		AutoUpdateCheckInterval:        "6h",
		DisableAutoReload:              true,
		Backends:                       &cli.BackendOverrides{OpenClaw: &cli.OpenClawOverride{BinaryPath: "/opt/openclaw"}},
		ProfileCommandOverrides:        map[string]string{"prof-1": "/opt/bin/agent"},
	}
	want := existing
	want.ServerURL = "https://api.new.example"
	want.AppURL = "https://new.example"
	want.Token = ""
	want.WorkspaceID = ""

	got := kfConfigForSetup(existing, "https://api.new.example", "https://new.example")

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("config after setup:\n got %#v\nwant %#v", got, want)
	}
	if got.WorkspacesRoot != existing.WorkspacesRoot {
		t.Fatalf("workspaces_root: want kept %q, got %q", existing.WorkspacesRoot, got.WorkspacesRoot)
	}
}

func TestKfConfigForSetupFromEmptyConfig(t *testing.T) {
	got := kfConfigForSetup(cli.CLIConfig{}, "https://api.new.example", "https://new.example")
	want := cli.CLIConfig{ServerURL: "https://api.new.example", AppURL: "https://new.example"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("config: got %#v, want %#v", got, want)
	}
}

func TestKfFormatSetupOverwritePromptShowsWorkspacesRoot(t *testing.T) {
	withRoot := kfFormatSetupOverwritePrompt(cli.CLIConfig{
		ServerURL:      "https://api.old.example",
		AppURL:         "https://old.example",
		WorkspaceID:    "ws-old",
		WorkspacesRoot: `D:\Users\cq\xuangene_workspaces`,
	}, "https://api.new.example", "https://new.example")

	for _, want := range []string{"server_url:", "app_url:", `workspaces_root: D:\Users\cq\xuangene_workspaces (kept)`, "Continue? [y/N]"} {
		if !strings.Contains(withRoot, want) {
			t.Fatalf("prompt missing %q:\n%s", want, withRoot)
		}
	}

	withoutRoot := kfFormatSetupOverwritePrompt(cli.CLIConfig{
		ServerURL: "https://api.old.example",
	}, "https://api.new.example", "https://new.example")
	if strings.Contains(withoutRoot, "workspaces_root:") {
		t.Fatalf("prompt lists a workspaces_root that is not configured:\n%s", withoutRoot)
	}
	for _, want := range []string{"server_url:", "app_url:", "Continue? [y/N]"} {
		if !strings.Contains(withoutRoot, want) {
			t.Fatalf("prompt missing %q:\n%s", want, withoutRoot)
		}
	}
}
