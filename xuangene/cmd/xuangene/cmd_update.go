package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/xuangene/xuangene/server/internal/cli"
)

var updateDownloadTimeout time.Duration = cli.DefaultUpdateDownloadTimeout

// === KF-BEGIN (3f4a5b6c-7d8e-4f90-9a12-b3c4d5e6f7a8) ===
// Indirect over cli.FetchLatestRelease so tests can stub the network call
// (same pattern as server/internal/daemon/auto_update.go).
var fetchLatestRelease = cli.FetchLatestRelease

// Indirect over the downloader so `--check` tests can prove the read-only path
// never reaches it.
var updateViaDownload = cli.UpdateViaDownloadWithTimeout

// === KF-END (4a5b6c7d-8e9f-4a01-9b23-c4d5e6f7a8b9) ===

var updateCmd = &cobra.Command{
	Use:   "update",
	Short: "Update xuangene to the latest version",
	RunE:  runUpdate,
}

func init() {
	updateCmd.Flags().DurationVar(&updateDownloadTimeout, "download-timeout", cli.DefaultUpdateDownloadTimeout, "Maximum time to wait for the release archive download")
	// === KF-BEGIN (9e1a7c35-4b62-4d81-a0f3-6c5d2e9b8a47) ===
	updateCmd.Flags().BoolVar(&kfUpdateCheck, "check", false, "Check whether a newer release exists, without downloading or installing anything")
	updateCmd.Flags().BoolVar(&kfUpdateManifest, "manifest", false, "Print the release's installable artifacts as JSON, without downloading them")
	updateCmd.Flags().StringVar(&kfUpdateOutput, "output", "text", "Output format for --check / --manifest: text or json")
	// === KF-END (b47f2d18-6a93-4c50-8e71-0d3b5a9c4e26) ===
}

func runUpdate(_ *cobra.Command, _ []string) error {
	// === KF-BEGIN (c62e8a40-1f75-4b93-8d26-7a0e4c9b5d13) ===
	// --manifest / --check are read-only: they must not be blocked by
	// download-only validation and must not touch the network on a dev build.
	if kfUpdateManifest {
		return kfRunUpdateManifest(kfUpdateOutput)
	}
	if kfUpdateCheck {
		return kfRunUpdateCheck(kfUpdateOutput)
	}
	// === KF-END (d73f9b51-2a86-4c04-9e37-8b1f5d0a6e24) ===
	if updateDownloadTimeout <= 0 {
		return fmt.Errorf("download timeout must be greater than zero")
	}

	// === KF-BEGIN (5b6c7d8e-9f0a-4b12-8c34-d5e6f7a8b9c0) ===
	// KF: a fork build must never update from the official GitHub channel —
	// the official binary would overwrite the fork's code. Require the
	// self-hosted channel to be configured before allowing any update.
	if cli.KFReleaseAPIBase() == "" {
		return fmt.Errorf("custom KF build: set XUANGENE_KF_RELEASE_API_BASE to the self-hosted release channel before running update")
	}
	// === KF-END (6c7d8e9f-0a1b-4c23-8d45-e6f7a8b9c0d1) ===

	fmt.Fprintf(os.Stderr, "Current version: %s (commit: %s, built: %s)\n", version, commit, date)

	// Check latest version from GitHub.
	latest, err := fetchLatestRelease()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: could not check latest version: %v\n", err)
	} else {
		latestVer := strings.TrimPrefix(latest.TagName, "v")
		currentVer := strings.TrimPrefix(version, "v")
		// === KF-BEGIN (e84a0c62-3b97-4d15-8f48-9c2a6e1b7f35) ===
		// 数值比较，不是字符串判等：两种段数是故意并存的（1.1.7 与打包的
		// v0.4.37.1）。字符串判等会把「领先」也判成可更新，点下去是降级。
		if kfCompareVersions(latestVer, currentVer) <= 0 {
			// === KF-END (f95b1d73-4c08-4e26-9a59-0d3b7f2c8a46) ===
			fmt.Fprintln(os.Stderr, "Already up to date.")
			return nil
		}
		fmt.Fprintf(os.Stderr, "Latest version:  %s\n\n", latest.TagName)
	}

	// Detect installation method and update accordingly.
	if cli.IsBrewInstall() {
		fmt.Fprintln(os.Stderr, "Updating via Homebrew...")
		output, err := cli.UpdateViaBrew()
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s\n", output)
			return fmt.Errorf("brew upgrade failed: %w\nYou can try manually: brew upgrade xuangene/tap/xuangene", err)
		}
		fmt.Fprintln(os.Stderr, "Update complete.")
		return nil
	}

	// Not installed via brew — download binary directly from GitHub Releases.
	if latest == nil {
		return fmt.Errorf("could not determine latest version; check https://github.com/xuangene/xuangene/releases/latest")
	}
	targetVersion := latest.TagName
	// === KF-BEGIN (7d8e9f0a-1b2c-4d23-8e45-f6a7b8c9d0e1) ===
	// KF: the download source is now the self-hosted channel when configured,
	// not GitHub Releases, so the log message should not claim GitHub.
	fmt.Fprintf(os.Stderr, "Downloading %s from the configured release channel...\n", targetVersion)
	// === KF-END (8e9f0a1b-2c3d-4e56-9f78-a7b8c9d0e1f2) ===
	output, err := updateViaDownload(targetVersion, updateDownloadTimeout)
	if err != nil {
		return fmt.Errorf("update failed: %w", err)
	}
	fmt.Fprintf(os.Stderr, "%s\nUpdate complete.\n", output)
	return nil
}
