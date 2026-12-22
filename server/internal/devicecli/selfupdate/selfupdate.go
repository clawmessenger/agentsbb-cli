// Package selfupdate stages, verifies and swaps single-file agentsbb CLI
// updates. Mirrors packages/agentsbb-cli/src/self-update.ts.
package selfupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ReleasesRepo is the GitHub repo that publishes the CLI releases.
const ReleasesRepo = "clawmessenger/agentsbb-cli"

const (
	StagedSuffix = ".new-"
	BackupSuffix = ".old-"
)

var releaseAssetNames = []string{
	"agentsbb-windows-x64.exe",
	"agentsbb-windows-x64-daemon-scripts.zip",
	"agentsbb-linux-x64",
	"agentsbb-linux-arm64",
	"agentsbb-linux-daemon-scripts.tar.gz",
	"agentsbb-darwin-arm64",
	"clawmessenger-windows-x64.exe",
	"clawmessenger-windows-x64-daemon-scripts.zip",
	"clawmessenger-linux-x64",
	"clawmessenger-linux-arm64",
	"clawmessenger-linux-daemon-scripts.tar.gz",
	"clawmessenger-darwin-arm64",
	"SHA256SUMS",
}

type ReleaseAsset struct {
	Name string
	URL  string
	Size int64
}

type ReleaseInfo struct {
	Version string
	Tag     string
	Assets  []ReleaseAsset
	// Source is "api" when resolved through the GitHub REST API or "cdn"
	// when recovered from the releases/latest/download redirect.
	Source string
}

func UpdateAPIBase() string {
	custom := strings.TrimSpace(os.Getenv("AGENTSBB_UPDATE_API"))
	if custom == "" {
		custom = strings.TrimSpace(os.Getenv("CLAWMESSENGER_UPDATE_API"))
	}
	if custom != "" {
		return strings.TrimRight(custom, "/")
	}
	return "https://api.github.com"
}

func UpdateWebBase() string {
	custom := strings.TrimSpace(os.Getenv("AGENTSBB_UPDATE_WEB"))
	if custom == "" {
		custom = strings.TrimSpace(os.Getenv("CLAWMESSENGER_UPDATE_WEB"))
	}
	if custom != "" {
		return strings.TrimRight(custom, "/")
	}
	return "https://github.com"
}

func UpdateToken() string {
	for _, key := range []string{"AGENTSBB_UPDATE_TOKEN", "CLAWMESSENGER_UPDATE_TOKEN", "GITHUB_TOKEN"} {
		if value := strings.TrimSpace(os.Getenv(key)); value != "" {
			return value
		}
	}
	return ""
}

var versionFromTagPattern = regexp.MustCompile(`(\d+\.\d+\.\d+)`)
var legacyTagPrefixPattern = regexp.MustCompile(`^(agentsbb|clawmessenger)-v?`)

func VersionFromTag(tag string) string {
	if match := versionFromTagPattern.FindStringSubmatch(tag); match != nil {
		return match[1]
	}
	return legacyTagPrefixPattern.ReplaceAllString(tag, "")
}

// CompareVersions compares dotted versions, ignoring any -prerelease suffix.
// Returns -1, 0 or 1.
func CompareVersions(a, b string) int {
	parse := func(v string) [3]int {
		if idx := strings.IndexByte(v, '-'); idx >= 0 {
			v = v[:idx]
		}
		parts := strings.Split(v, ".")
		var out [3]int
		for i := 0; i < 3 && i < len(parts); i++ {
			out[i], _ = strconv.Atoi(parts[i])
		}
		return out
	}
	pa, pb := parse(a), parse(b)
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			if pa[i] > pb[i] {
				return 1
			}
			return -1
		}
	}
	return 0
}

func AssetNameForPlatform(platform, arch string) string {
	switch normalizePlatform(platform) {
	case "windows":
		if normalizeArch(arch) == "amd64" {
			return "agentsbb-windows-x64.exe"
		}
	case "darwin":
		if normalizeArch(arch) == "arm64" {
			return "agentsbb-darwin-arm64"
		}
	case "linux":
		switch normalizeArch(arch) {
		case "arm64":
			return "agentsbb-linux-arm64"
		case "amd64":
			return "agentsbb-linux-x64"
		}
	}
	return ""
}

func normalizePlatform(platform string) string {
	if platform == "" {
		platform = runtime.GOOS
	}
	if platform == "win32" {
		return "windows"
	}
	return platform
}

func normalizeArch(arch string) string {
	if arch == "" {
		arch = runtime.GOARCH
	}
	if arch == "x64" {
		return "amd64"
	}
	return arch
}

func httpGet(ctx context.Context, client *http.Client, rawURL string, headers map[string]string) (int, http.Header, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, nil, nil, err
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return resp.StatusCode, resp.Header, nil, err
	}
	return resp.StatusCode, resp.Header, data, nil
}

func resolveLatestTagViaCDN(ctx context.Context, platform, arch, probeAsset string) (string, error) {
	if probeAsset == "" {
		probeAsset = AssetNameForPlatform(platform, arch)
	}
	if probeAsset == "" {
		probeAsset = "SHA256SUMS"
	}
	client := &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	url := fmt.Sprintf("%s/%s/releases/latest/download/%s", UpdateWebBase(), ReleasesRepo, probeAsset)
	status, headers, _, err := httpGet(ctx, client, url, map[string]string{"User-Agent": "agentsbb-cli"})
	if err != nil {
		return "", err
	}
	location := headers.Get("Location")
	match := regexp.MustCompile(`/releases/download/([^/]+)/`).FindStringSubmatch(location)
	if match == nil {
		return "", fmt.Errorf("could not resolve the latest tag from the release CDN (HTTP %d)", status)
	}
	return match[1], nil
}

func FetchLatestRelease(ctx context.Context, client *http.Client, platform, arch string) (ReleaseInfo, error) {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	apiFailure := ""
	apiURL := fmt.Sprintf("%s/repos/%s/releases/latest", UpdateAPIBase(), ReleasesRepo)
	headers := map[string]string{"User-Agent": "agentsbb-cli", "Accept": "application/vnd.github+json"}
	if token := UpdateToken(); token != "" {
		headers["Authorization"] = "Bearer " + token
	}
	status, _, data, err := httpGet(ctx, client, apiURL, headers)
	if err == nil && status == 200 {
		var body struct {
			TagName string `json:"tag_name"`
			Assets  []struct {
				Name               string `json:"name"`
				BrowserDownloadURL string `json:"browser_download_url"`
				Size               int64  `json:"size"`
			} `json:"assets"`
		}
		if json.Unmarshal(data, &body) == nil {
			assets := make([]ReleaseAsset, 0, len(body.Assets))
			for _, item := range body.Assets {
				if item.Name != "" && item.BrowserDownloadURL != "" {
					assets = append(assets, ReleaseAsset{Name: item.Name, URL: item.BrowserDownloadURL, Size: item.Size})
				}
			}
			return ReleaseInfo{Version: VersionFromTag(body.TagName), Tag: body.TagName, Assets: assets, Source: "api"}, nil
		}
		apiFailure = "invalid response shape"
	} else if err != nil {
		apiFailure = err.Error()
	} else {
		apiFailure = fmt.Sprintf("HTTP %d", status)
	}
	assetName := AssetNameForPlatform(platform, arch)
	tag, cdnErr := resolveLatestTagViaCDN(ctx, platform, arch, assetName)
	if cdnErr != nil {
		return ReleaseInfo{}, fmt.Errorf("release lookup failed: API %s; %v", apiFailure, cdnErr)
	}
	assets := make([]ReleaseAsset, 0, len(releaseAssetNames))
	for _, name := range releaseAssetNames {
		assets = append(assets, ReleaseAsset{
			Name: name,
			URL:  fmt.Sprintf("%s/%s/releases/download/%s/%s", UpdateWebBase(), ReleasesRepo, tag, name),
		})
	}
	return ReleaseInfo{Version: VersionFromTag(tag), Tag: tag, Assets: assets, Source: "cdn"}, nil
}

var shaLinePattern = regexp.MustCompile(`(?i)^([0-9a-f]{64})\s+\*?(.+)$`)

// ParseSha256Sums parses SHA256SUMS ("<hex>  <name>" per line) into a
// name -> hex map.
func ParseSha256Sums(text string) map[string]string {
	sums := map[string]string{}
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		match := shaLinePattern.FindStringSubmatch(strings.TrimSpace(line))
		if match != nil {
			sums[strings.TrimSpace(match[2])] = strings.ToLower(match[1])
		}
	}
	return sums
}

func Sha256File(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

func StagedPath(target, version string) string { return target + StagedSuffix + version }

type StagedUpdate struct {
	File    string
	Version string
}

// FindStaged returns staged updates sitting next to the install, newest
// version first.
func FindStaged(target string) []StagedUpdate {
	dir := filepath.Dir(target)
	base := filepath.Base(target)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	prefix := base + StagedSuffix
	out := make([]StagedUpdate, 0)
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, prefix) && len(name) > len(prefix) {
			out = append(out, StagedUpdate{File: filepath.Join(dir, name), Version: name[len(prefix):]})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return CompareVersions(out[i].Version, out[j].Version) > 0 })
	return out
}

type StageResult struct {
	Version string
	Asset   string
	Path    string
	Bytes   int64
	Source  string
}

type MirrorPlan struct {
	Version   string
	AssetName string
	Sha256    string
	Mirrors   []string
}

func downloadAsset(ctx context.Context, client *http.Client, rawURL, dest, expectedSHA string) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "agentsbb-cli")
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return 0, err
	}
	partial := dest + ".part"
	file, err := os.Create(partial)
	if err != nil {
		return 0, err
	}
	cleanup := func() {
		_ = file.Close()
		_ = os.Remove(partial)
	}
	hasher := sha256.New()
	count, err := io.Copy(io.MultiWriter(file, hasher), resp.Body)
	if err != nil {
		cleanup()
		return 0, err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(partial)
		return 0, err
	}
	actual := hex.EncodeToString(hasher.Sum(nil))
	if expectedSHA != "" && !strings.EqualFold(actual, expectedSHA) {
		_ = os.Remove(partial)
		return 0, fmt.Errorf("checksum mismatch: expected %s, got %s", expectedSHA, actual)
	}
	if err := os.Rename(partial, dest); err != nil {
		_ = os.Remove(partial)
		return 0, err
	}
	if normalizePlatform("") != "windows" {
		_ = os.Chmod(dest, 0o755)
	}
	return count, nil
}

// StageUpdate downloads and verifies a release asset, then leaves it staged
// next to the install. The live executable is never touched here.
func StageUpdate(ctx context.Context, client *http.Client, release ReleaseInfo, target, platform, arch string) (StageResult, error) {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	assetName := AssetNameForPlatform(platform, arch)
	if assetName == "" {
		return StageResult{}, fmt.Errorf("no release asset for %s/%s", platform, arch)
	}
	var asset, sumsAsset *ReleaseAsset
	for i := range release.Assets {
		if release.Assets[i].Name == assetName {
			asset = &release.Assets[i]
		}
		if release.Assets[i].Name == "SHA256SUMS" {
			sumsAsset = &release.Assets[i]
		}
	}
	if asset == nil {
		return StageResult{}, fmt.Errorf("release %s has no asset named %s", release.Tag, assetName)
	}
	if sumsAsset == nil {
		return StageResult{}, fmt.Errorf("release %s has no SHA256SUMS; refusing to install unverified binary", release.Tag)
	}
	status, _, sumsBody, err := httpGet(ctx, client, sumsAsset.URL, map[string]string{"User-Agent": "agentsbb-cli"})
	if err != nil {
		return StageResult{}, fmt.Errorf("SHA256SUMS download failed: %w", err)
	}
	if status != 200 {
		return StageResult{}, fmt.Errorf("SHA256SUMS download failed: HTTP %d", status)
	}
	expected := ParseSha256Sums(string(sumsBody))[assetName]
	if expected == "" {
		return StageResult{}, fmt.Errorf("SHA256SUMS does not list %s", assetName)
	}
	dest := StagedPath(target, release.Version)
	size, err := downloadAsset(ctx, client, asset.URL, dest, expected)
	if err != nil {
		return StageResult{}, fmt.Errorf("download failed: %w", err)
	}
	return StageResult{Version: release.Version, Asset: assetName, Path: dest, Bytes: size}, nil
}

// StageUpdateFromMirrors downloads and verifies a server-selected version from
// the ordered mirror list.
func StageUpdateFromMirrors(ctx context.Context, client *http.Client, plan MirrorPlan, target, serverURL string, onStage func(stage, source string)) (StageResult, error) {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	var failures []string
	for _, mirror := range plan.Mirrors {
		if mirror == "" {
			continue
		}
		url := mirror
		if strings.HasPrefix(mirror, "/") {
			url = strings.TrimRight(serverURL, "/") + mirror
		}
		if plan.Sha256 == "" {
			failures = append(failures, url+": no checksum supplied, refusing to install")
			continue
		}
		if onStage != nil {
			onStage("downloading", url)
		}
		dest := StagedPath(target, plan.Version)
		size, err := downloadAsset(ctx, client, url, dest, plan.Sha256)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", url, err))
			continue
		}
		if onStage != nil {
			onStage("verifying", url)
		}
		return StageResult{Version: plan.Version, Asset: plan.AssetName, Path: dest, Bytes: size, Source: url}, nil
	}
	if len(failures) > 0 {
		return StageResult{}, errors.New(strings.Join(failures, "; "))
	}
	return StageResult{}, errors.New("no download mirrors configured")
}

type ApplyResult struct {
	Applied bool
	Version string
	Reason  string
}

// ApplyStagedUpdate swaps a staged update into place. Safe to call on every
// start: no-op when nothing is staged. The previous binary is kept as
// <target>.old-<ts> until a later start cleans it up.
func ApplyStagedUpdate(target, platform string) ApplyResult {
	staged := FindStaged(target)
	if len(staged) == 0 {
		return ApplyResult{}
	}
	newest := staged[0]
	backup := fmt.Sprintf("%s%s%d", target, BackupSuffix, time.Now().UnixMilli())
	movedAside := false
	if _, err := os.Stat(target); err == nil {
		if err := os.Rename(target, backup); err == nil {
			movedAside = true
		}
	}
	if err := os.Rename(newest.File, target); err != nil {
		if movedAside {
			if _, statErr := os.Stat(target); os.IsNotExist(statErr) {
				_ = os.Rename(backup, target)
			}
		}
		_ = os.Remove(newest.File)
		return ApplyResult{Applied: false, Reason: err.Error()}
	}
	if normalizePlatform(platform) != "windows" {
		_ = os.Chmod(target, 0o755)
	}
	return ApplyResult{Applied: true, Version: newest.Version}
}

type backupEntry struct {
	File string
	TS   string
}

// findBackups lists every <target>.old-<ts> backup next to the install,
// newest first.
func findBackups(target string) []backupEntry {
	dir := filepath.Dir(target)
	base := filepath.Base(target)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	prefix := base + BackupSuffix
	out := make([]backupEntry, 0)
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, prefix) {
			out = append(out, backupEntry{File: filepath.Join(dir, name), TS: name[len(prefix):]})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].TS > out[j].TS })
	return out
}

type HealResult struct {
	Healed bool
	From   string
	Staged string
}

func isUsableFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Size() > 0
}

// HealInstall restores target if it went missing between the two renames of a
// swap: prefer the staged file (the version we meant to install), then the
// newest usable backup.
func HealInstall(target string) HealResult {
	if _, err := os.Stat(target); err == nil {
		return HealResult{}
	}
	if staged := FindStaged(target); len(staged) > 0 && isUsableFile(staged[0].File) {
		if err := os.Rename(staged[0].File, target); err == nil {
			return HealResult{Healed: true, Staged: staged[0].File}
		}
	}
	for _, backup := range findBackups(target) {
		if !isUsableFile(backup.File) {
			continue
		}
		if err := os.Rename(backup.File, target); err == nil {
			return HealResult{Healed: true, From: backup.File}
		}
	}
	return HealResult{}
}

// CleanupStaleBackups deletes stale <target>.old-* backups, keeping the most
// recent keep entries.
func CleanupStaleBackups(target string, keep int) []string {
	backups := findBackups(target)
	if len(backups) <= keep {
		return nil
	}
	removed := make([]string, 0)
	for _, backup := range backups[keep:] {
		if err := os.Remove(backup.File); err == nil {
			removed = append(removed, filepath.Base(backup.File))
		}
	}
	return removed
}

type UpdatePlan struct {
	CurrentVersion  string
	LatestVersion   string
	UpdateAvailable bool
	AssetName       string
	Release         ReleaseInfo
}

func CheckForUpdate(ctx context.Context, client *http.Client, current, platform, arch string) (UpdatePlan, error) {
	release, err := FetchLatestRelease(ctx, client, platform, arch)
	if err != nil {
		return UpdatePlan{}, err
	}
	return UpdatePlan{
		CurrentVersion: current, LatestVersion: release.Version,
		UpdateAvailable: CompareVersions(release.Version, current) > 0,
		AssetName:       AssetNameForPlatform(platform, arch), Release: release,
	}, nil
}
