package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/xuangene/xuangene/server/internal/cli"
)

func TestRunUpdateRejectsNonPositiveDownloadTimeout(t *testing.T) {
	orig := updateDownloadTimeout
	updateDownloadTimeout = 0
	t.Cleanup(func() { updateDownloadTimeout = orig })

	err := runUpdate(nil, nil)
	if err == nil || !strings.Contains(err.Error(), "download timeout must be greater than zero") {
		t.Fatalf("runUpdate error = %v, want download timeout validation", err)
	}
}

func TestUpdateCommandRegistersDownloadTimeoutFlag(t *testing.T) {
	flag := updateCmd.Flags().Lookup("download-timeout")
	if flag == nil {
		t.Fatal("updateCmd is missing --download-timeout")
	}
	if got := flag.DefValue; got != (120 * time.Second).String() {
		t.Fatalf("--download-timeout default = %q, want %q", got, (120 * time.Second).String())
	}
}

func TestRunUpdateRefusesOfficialChannelForKfBuild(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "")
	origTimeout := updateDownloadTimeout
	updateDownloadTimeout = 120 * time.Second
	t.Cleanup(func() { updateDownloadTimeout = origTimeout })
	// M4: stub the package-level indirect layer so the red-light phase never
	// makes a real network request to the official GitHub API.
	origFetch := fetchLatestRelease
	fetchLatestRelease = func() (*cli.GitHubRelease, error) {
		return nil, errors.New("stub: no network in tests")
	}
	t.Cleanup(func() { fetchLatestRelease = origFetch })

	err := runUpdate(nil, nil)
	if err == nil || !strings.Contains(err.Error(), "XUANGENE_KF_RELEASE_API_BASE") {
		t.Fatalf("runUpdate error = %v, want XUANGENE_KF_RELEASE_API_BASE hint", err)
	}
}
