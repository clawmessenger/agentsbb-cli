package daemon

import (
	"context"
	"log/slog"
	"testing"

	"github.com/xuangene/xuangene/server/internal/cli"
)

func TestKfTryAutoUpdateAcceptsAgentsbbReleaseTag(t *testing.T) {
	d, restartCalls := newAutoUpdateTestDaemon(t, "v1.1.22")
	withStubRelease(t, &cli.GitHubRelease{TagName: "agentsbb-v2.0.0"}, nil)
	var target string
	upgraded := false
	d.runUpdateFn = func(got string) (string, error) {
		target = got
		upgraded = true
		return "upgraded", nil
	}

	d.tryAutoUpdate(context.Background())

	if !upgraded || target != "agentsbb-v2.0.0" {
		t.Fatalf("runUpdateFn target = %q (called=%v), want agentsbb-v2.0.0", target, upgraded)
	}
	if restartCalls.Load() != 1 {
		t.Fatalf("triggerRestart fired %d times, want 1", restartCalls.Load())
	}
}

func TestKfAutoUpdateSkipsSameAgentsbbTagVersion(t *testing.T) {
	d, restartCalls := newAutoUpdateTestDaemon(t, "2.0.0")
	withStubRelease(t, &cli.GitHubRelease{TagName: "agentsbb-v2.0.0"}, nil)

	d.tryAutoUpdate(context.Background())

	if restartCalls.Load() != 0 {
		t.Fatalf("triggerRestart fired for agentsbb-v2.0.0 when current is 2.0.0")
	}
}

func TestKfRunUpdateAllowsGithubTagAndCallsDownload(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "https://api.github.com/repos/clawmessenger/agentsbb-cli/releases")
	origBrew := isBrewInstall
	isBrewInstall = func() bool { return false }
	t.Cleanup(func() { isBrewInstall = origBrew })
	origDownload := kfUpdateViaDownload
	var got []string
	kfUpdateViaDownload = func(target string) (string, error) {
		got = append(got, target)
		return "Downloaded " + target, nil
	}
	t.Cleanup(func() { kfUpdateViaDownload = origDownload })

	d := &Daemon{logger: slog.Default()}
	for _, target := range []string{"agentsbb-v2.0.0", "2.0.0"} {
		out, err := d.runUpdate(target)
		if err != nil {
			t.Fatalf("runUpdate(%q): %v", target, err)
		}
		if out != "Downloaded "+target {
			t.Fatalf("runUpdate(%q) output = %q", target, out)
		}
	}
	if len(got) != 2 || got[0] != "agentsbb-v2.0.0" || got[1] != "2.0.0" {
		t.Fatalf("download targets = %v, want [agentsbb-v2.0.0 2.0.0]", got)
	}
}
