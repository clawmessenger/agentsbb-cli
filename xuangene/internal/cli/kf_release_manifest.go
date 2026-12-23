package cli

// 犇马工作台安装/升级 CLI 用的 release 元数据（设计 §13.6）。
// 命名规则与校验和解析全部复用 update.go 里那一份，这里不另写。

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// KfReleaseArtifact 是渠道上一个可安装产物。os 用 §13.1 的取值域（macos，
// 不是 darwin），format 由文件名后缀决定。
type KfReleaseArtifact struct {
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	Format string `json:"format"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	RcHub  string `json:"rc_hub"`
}

const (
	KfRcHubAvailable   = "available"
	KfRcHubUnavailable = "unavailable"
)

// kfRcHubAvailability returns the frozen rc_hub value for a platform. Only
// platforms whose xuangene release carries hub+bridge are available.
func kfRcHubAvailability(osName, arch string) string {
	switch osName {
	case "windows":
		if arch == "amd64" {
			return KfRcHubAvailable
		}
	case "linux":
		if arch == "amd64" || arch == "arm64" {
			return KfRcHubAvailable
		}
	case "macos":
		if arch == "arm64" {
			return KfRcHubAvailable
		}
	}
	return KfRcHubUnavailable
}

// kfStaticRcHubValue treats missing/unknown manifest values conservatively as
// unavailable.
func kfStaticRcHubValue(v string) string {
	if v == KfRcHubAvailable {
		return KfRcHubAvailable
	}
	return KfRcHubUnavailable
}

// KfReleaseManifest 是 --manifest 的完整回答。失败时只带 ok/code/message：
// 没有可用产物就不该让调用方从半份数据里猜。
type KfReleaseManifest struct {
	OK      bool   `json:"ok"`
	Version string `json:"version,omitempty"`
	Channel string `json:"channel,omitempty"`
	// Source 只做诊断，不参与决策：manifest = 静态 {base}/{tag}/manifest.json；
	// assets = asset 里的 manifest.json 或旧 assets+checksums 回落；
	// 缺失 = 还没走到任何来源就失败了（不许把「不知道」写成 assets）。
	Source    string              `json:"source,omitempty"`
	Artifacts []KfReleaseArtifact `json:"artifacts,omitempty"`
	Code      string              `json:"code,omitempty"`
	Message   string              `json:"message,omitempty"`
}

// kfManifestTargets 是渠道上可能出现的平台组合。darwin 是 Go 的 GOOS，
// 对外报 macos；渠道上没有的组合跳过，不报错。
var kfManifestTargets = []struct{ OS, Arch string }{
	{"windows", "amd64"},
	{"windows", "arm64"},
	{"darwin", "arm64"},
	{"darwin", "amd64"},
	{"linux", "amd64"},
	{"linux", "arm64"},
}

// 注入点：测试里替换，不碰网络。
var (
	kfManifestRelease  = FetchLatestRelease
	kfManifestFetchURL = fetchURLBytes
	kfManifestChannel  = KfReleaseChannel
)

// kfManifestURL 是 artifacts[].url 的唯一构造点：https 的 asset URL 原样
// 使用；否则用 channel 拼 {channel}/{tag}/{file}；channel 为空则硬失败。
// 任何情况下都不把一个 http:// 的 URL 放进清单——这是产物的最终形态约束，
// 不是某一分支的补丁。
func kfManifestURL(channel, tag, file, assetURL string) (string, error) {
	if strings.HasPrefix(strings.ToLower(assetURL), "https://") {
		return assetURL, nil
	}
	if kfChannelIsGitHub(channel) {
		return "", fmt.Errorf("GitHub channel returned a non-https asset url (%s); refusing to rebuild it from %s", assetURL, channel)
	}
	base := strings.TrimRight(channel, "/")
	if base == "" {
		return "", fmt.Errorf("channel returned a non-https asset url (%s) and no base is configured to rebuild it", assetURL)
	}
	return base + "/" + tag + "/" + file, nil
}

// kfStaticManifest 是打包流水线写在 checksums.txt 旁边的 manifest.json
// （设计 §13.7）。file 是裸文件名：消费方用自己的 base 拼 URL，渠道搬家
// 就不用重新打包。
type kfStaticManifest struct {
	Version   string             `json:"version"`
	Artifacts []kfStaticArtifact `json:"artifacts"`
}

type kfStaticArtifact struct {
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	Format string `json:"format"`
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
	RcHub  string `json:"rc_hub,omitempty"`
}

// manifest.json 是外部输入：file 直接拼进下载 URL，sha256 直接用于校验，
// 所以两条都在信任边界上校验，不合格整份拒绝。service 侧做同样的校验。
var (
	kfManifestBareFile = regexp.MustCompile(`^[^/\\]+$`)
	kfManifestHexSHA2  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// 官方渠道把 manifest.json 作为 release asset 发布，地址不是 {base}/{tag}/…
// 形状，所以拉不到静态路径时按这个精确名再找一次。
const kfStaticManifestName = "manifest.json"

// kfHTTPStatusError 让调用方区分「404 不存在」和「渠道坏了」。Error() 的文本
// 必须与原来的 fmt.Errorf 完全一致：update.go 的两个调用方会原样报给用户。
type kfHTTPStatusError struct {
	StatusCode int
	URL        string
}

func (e *kfHTTPStatusError) Error() string {
	return fmt.Sprintf("HTTP %d from %s", e.StatusCode, e.URL)
}

// KfBuildReleaseManifest 只读地拼出安装元数据。不下载任何产物。
func KfBuildReleaseManifest() KfReleaseManifest {
	channel := kfManifestChannel()

	release, err := kfManifestRelease()
	if err != nil {
		return kfManifestFailure("release-check-failed", fmt.Sprintf("fetch release metadata: %v", err))
	}
	version := KfVersionFromTag(release.TagName)
	if version == "" {
		return kfManifestFailure("release-check-failed", "release channel returned no version tag")
	}

	// 零安装入口：{base}/{tag}/manifest.json 由打包流水线生成，不需要先有
	// CLI。有它就照它回答（file 用自己的 base 拼绝对 URL）；旧 release 没有
	// 这个文件，回落到 assets + checksums。
	if doc, handled := kfManifestFromStatic(channel, release, version); handled {
		return doc
	}

	// checksums.txt 找不到、读不到、或少条目，都算这个 release 不可校验：
	// 不可校验的产物不是「能安装」的答案，不能给 ok:true + sha256:null。
	manifestAsset, err := findChecksumManifestAsset(release.Assets)
	if err != nil {
		return kfManifestFailure("checksums-incomplete", err.Error())
	}
	manifestData, err := kfManifestFetchURL(manifestAsset.BrowserDownloadURL, 30*time.Second)
	if err != nil {
		return kfManifestFailure("checksums-incomplete", fmt.Sprintf("download %s: %v", ChecksumManifestName, err))
	}

	artifacts := make([]KfReleaseArtifact, 0, len(kfManifestTargets))
	for _, target := range kfManifestTargets {
		asset, err := findReleaseAsset(release.Assets, version, target.OS, target.Arch)
		if err != nil {
			continue // 渠道上没有这个平台
		}
		sum, err := parseChecksumManifest(manifestData, asset.Name)
		if err != nil {
			return kfManifestFailure("checksums-incomplete", fmt.Sprintf("%s: %v", asset.Name, err))
		}
		url, err := kfManifestURL(channel, release.TagName, asset.Name, asset.BrowserDownloadURL)
		if err != nil {
			return kfManifestFailure("release-check-failed", err.Error())
		}
		osName := kfManifestOSName(target.OS)
		artifacts = append(artifacts, KfReleaseArtifact{
			OS:     osName,
			Arch:   target.Arch,
			Format: kfManifestFormat(asset.Name),
			URL:    url,
			SHA256: sum,
			RcHub:  kfRcHubAvailability(osName, target.Arch),
		})
	}
	if len(artifacts) == 0 {
		return kfManifestFailure("release-check-failed", "release has no artifacts for any supported platform")
	}

	return KfReleaseManifest{
		OK:        true,
		Version:   version,
		Channel:   channel,
		Source:    "assets",
		Artifacts: artifacts,
	}
}

func kfManifestFailure(code, message string) KfReleaseManifest {
	return KfReleaseManifest{OK: false, Code: code, Message: message}
}

// kfManifestFromStatic 取静态产物清单。三种渠道形状按固定顺序试：
//  1. {channel}/{tag}/manifest.json（KF 自托管渠道）；
//  2. release assets 里精确名为 manifest.json 的那条的下载地址（官方 GitHub
//     release：文件在 releases/download/... 而不是 API 路径下）；
//  3. 只有**两者都明确不存在（404）**才 handled=false，回落到 assets+checksums
//     （旧 release 本来没有清单）。
//
// 其余情况一律硬失败：拿到了但读不懂（坏 JSON、空清单、条目不合格）是
// checksums-incomplete；渠道答了但读不到（超时、连接断、5xx）是
// release-check-failed。静默回落到一个仍然有效但更旧的数据源，会把渠道故障
// 藏起来——用户看到的是「一切正常，只是没有新版本」。
func kfManifestFromStatic(channel string, release *GitHubRelease, version string) (KfReleaseManifest, bool) {
	data, absent, fromAsset, err := kfFetchStaticManifest(channel, release)
	if err != nil {
		return kfManifestFailure("release-check-failed", fmt.Sprintf("fetch manifest.json: %v", err)), true
	}
	if absent {
		return KfReleaseManifest{}, false
	}

	var static kfStaticManifest
	if err := json.Unmarshal(data, &static); err != nil {
		return kfManifestFailure("checksums-incomplete", fmt.Sprintf("manifest.json is not valid JSON: %v", err)), true
	}
	if len(static.Artifacts) == 0 {
		return kfManifestFailure("checksums-incomplete", "manifest.json lists no artifacts"), true
	}
	for _, a := range static.Artifacts {
		if !kfManifestFileOK(a.File) || !kfManifestHexSHA2.MatchString(a.SHA256) {
			return kfManifestFailure("checksums-incomplete", fmt.Sprintf("manifest.json: invalid artifact entry for %q", a.File)), true
		}
	}

	// 清单能写出一行，不代表文件就在渠道上。只要有一条对不上就整份拒绝：
	// 部分返回会让面板把「渠道数据坏了」显示成「本平台暂不提供」。
	known := make(map[string]string, len(release.Assets))
	for _, asset := range release.Assets {
		known[asset.Name] = asset.BrowserDownloadURL
	}
	artifacts := make([]KfReleaseArtifact, 0, len(static.Artifacts))
	for _, a := range static.Artifacts {
		assetURL, ok := known[a.File]
		if !ok {
			return kfManifestFailure("checksums-incomplete", fmt.Sprintf("manifest.json references %q, which is not present in the release assets", a.File)), true
		}
		url, err := kfManifestURL(channel, release.TagName, a.File, assetURL)
		if err != nil {
			return kfManifestFailure("release-check-failed", err.Error()), true
		}
		format := a.Format
		if format == "" {
			format = kfManifestFormat(a.File)
		}
		osName := kfManifestOSName(a.OS)
		artifacts = append(artifacts, KfReleaseArtifact{
			OS:     osName,
			Arch:   a.Arch,
			Format: format,
			URL:    url,
			SHA256: a.SHA256,
			RcHub:  kfStaticRcHubValue(a.RcHub),
		})
	}

	// 来源只做诊断：静态清单是 manifest；asset 里的 manifest.json 与旧
	// assets+checksums 都算 assets。未知来源不写这个键，绝不当 assets。
	source := "manifest"
	if fromAsset {
		source = "assets"
	}
	return KfReleaseManifest{
		OK:        true,
		Version:   version,
		Channel:   channel,
		Source:    source,
		Artifacts: artifacts,
	}, true
}

// kfFetchStaticManifest 取静态清单字节。absent=true 才表示「这个 release 没有
// manifest.json」：静态路径 404 且 assets 里也没有同名条目。fromAsset 记录字节
// 是否来自 release asset（官方渠道形状），供 source 字段区分。任何其它错误都
// 原样返回，由调用方归为 release-check-failed（可重试），不回落到旧数据源。
func kfFetchStaticManifest(channel string, release *GitHubRelease) ([]byte, bool, bool, error) {
	if !kfChannelIsGitHub(channel) {
		staticURL := strings.TrimRight(channel, "/") + "/" + release.TagName + "/" + kfStaticManifestName
		data, err := kfManifestFetchURL(staticURL, 30*time.Second)
		if err == nil {
			return data, false, false, nil
		}
		var statusErr *kfHTTPStatusError
		if !errors.As(err, &statusErr) || statusErr.StatusCode != http.StatusNotFound {
			return nil, false, false, err
		}
	}

	// GitHub release assets carry manifest.json directly under the release's
	// browser_download_url; site channels only fall back here after the
	// {channel}/{tag}/manifest.json probe returned 404.
	for _, asset := range release.Assets {
		if asset.Name != kfStaticManifestName || asset.BrowserDownloadURL == "" {
			continue
		}
		data, err := kfManifestFetchURL(asset.BrowserDownloadURL, 30*time.Second)
		if err != nil {
			return nil, false, false, err
		}
		return data, false, true, nil
	}
	return nil, true, false, nil
}

// kfManifestFileOK：file 必须是裸文件名。清单是外部输入，不校验就等于让清单
// 决定 URL 拼到哪去。
func kfManifestFileOK(name string) bool {
	return name != "" && kfManifestBareFile.MatchString(name) && !strings.Contains(name, "..")
}

func kfManifestOSName(goos string) string {
	if goos == "darwin" {
		return "macos"
	}
	return goos
}

func kfManifestFormat(assetName string) string {
	switch {
	case strings.HasSuffix(assetName, ".tar.gz"):
		return "tar.gz"
	case strings.HasSuffix(assetName, ".zip"):
		return "zip"
	default:
		return "binary"
	}
}
