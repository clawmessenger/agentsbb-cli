package cli

import (
	"os"
	"regexp"
	"strings"
)

// OfficialReleaseAPIBase is the upstream GitHub releases API base. Kept as a
// constant so the KF switch in update.go can name it explicitly.
const OfficialReleaseAPIBase = "https://api.github.com/repos/xuangene/xuangene/releases"

// DefaultCloudConfigBase is the site channel base used to derive the cloud
// config endpoint (/config); it is decoupled from the release API channel.
const DefaultCloudConfigBase = "https://www.xuangene.com/api/kf/cli/releases"

// kfReleaseBaseDefault is baked at build time by kf_package_cli.ps1 via
//
//	-X github.com/xuangene/xuangene/server/internal/cli.kfReleaseBaseDefault=<url>
//
// when -ReleaseBase is given. Zero value means the build was not baked with a
// self-hosted channel (official-style build).
var kfReleaseBaseDefault string

// kfCloudConfigBaseDefault is baked at build time by kf_package_cli.ps1 via
// -X ...cli.kfCloudConfigBaseDefault=<url>. It defaults to the site channel
// even for GitHub-release builds.
var kfCloudConfigBaseDefault = DefaultCloudConfigBase

var (
	kfGitHubReleaseBasePattern         = regexp.MustCompile(`^https://api\.github\.com/repos/[^/]+/[^/]+/releases$`)
	kfAgentsbbGitHubReleaseBasePattern = regexp.MustCompile(`^https://api\.github\.com/repos/clawmessenger/agentsbb-cli/releases$`)
)

// KFCloudConfigBase returns the base used to resolve the cloud config
// endpoint: env override > baked default > site default.
func KFCloudConfigBase() string {
	if v := strings.TrimSpace(os.Getenv("XUANGENE_KF_CLOUD_CONFIG_BASE")); v != "" {
		return strings.TrimRight(v, "/")
	}
	if v := strings.TrimSpace(kfCloudConfigBaseDefault); v != "" {
		return strings.TrimRight(v, "/")
	}
	return DefaultCloudConfigBase
}

func kfChannelIsGitHub(base string) bool {
	return kfGitHubReleaseBasePattern.MatchString(strings.TrimRight(strings.TrimSpace(base), "/"))
}

func kfChannelIsAgentsbbGitHub(base string) bool {
	return kfAgentsbbGitHubReleaseBasePattern.MatchString(strings.TrimRight(strings.TrimSpace(base), "/"))
}

// KfVersionFromTag returns the bare version from release tags such as
// agentsbb-v2.0.0, clawmessenger-v1.3.0, v1.1.22, or bare 2.0.0.
func KfVersionFromTag(tag string) string {
	s := strings.TrimSpace(tag)
	for _, prefix := range []string{"agentsbb-v", "clawmessenger-v", "v"} {
		if strings.HasPrefix(s, prefix) {
			return strings.TrimPrefix(s, prefix)
		}
	}
	return s
}

// KfReleaseTagFor maps a version (bare or prefixed) to the active channel's
// release tag: the unified clawmessenger/agentsbb-cli GitHub release uses
// agentsbb-v<ver>; the official upstream and site channels use v<ver>.
func KfReleaseTagFor(version string) string {
	v := KfVersionFromTag(version)
	if kfChannelIsAgentsbbGitHub(KfReleaseChannel()) {
		return "agentsbb-v" + v
	}
	return "v" + v
}

// KFReleaseAPIBase returns the base URL for CLI release metadata lookups with
// the following priority:
//
//  1. XUANGENE_KF_RELEASE_API_BASE env var  → highest priority, overrides everything
//  2. Build-time baked default               → from -ReleaseBase ldflags
//  3. Neither set                            → "" (official GitHub behaviour)
//
// Callers treat "" as "use the official GitHub API" so an unconfigured
// deployment behaves exactly like upstream.
func KFReleaseAPIBase() string {
	if v := strings.TrimSpace(os.Getenv("XUANGENE_KF_RELEASE_API_BASE")); v != "" {
		return strings.TrimRight(v, "/")
	}
	if v := strings.TrimSpace(kfReleaseBaseDefault); v != "" {
		return strings.TrimRight(v, "/")
	}
	return ""
}

// KfReleaseChannel 是实际使用的渠道 base：env / 构建期覆盖优先，都没有时是
// 官方 GitHub base。`update --check` 与 `update --manifest` 必须共用这一份，
// 否则两边报的「从哪查的」会分叉。只裁尾部斜杠，不改大小写、端口或 scheme。
func KfReleaseChannel() string {
	if v := KFReleaseAPIBase(); v != "" {
		return v
	}
	return OfficialReleaseAPIBase
}
