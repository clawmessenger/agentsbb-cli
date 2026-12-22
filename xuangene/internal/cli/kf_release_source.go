package cli

import (
	"os"
	"strings"
)

// OfficialReleaseAPIBase is the upstream GitHub releases API base. Kept as a
// constant so the KF switch in update.go can name it explicitly.
const OfficialReleaseAPIBase = "https://api.github.com/repos/xuangene/xuangene/releases"

// kfReleaseBaseDefault is baked at build time by kf_package_cli.ps1 via
//
//	-X github.com/xuangene/xuangene/server/internal/cli.kfReleaseBaseDefault=<url>
//
// when -ReleaseBase is given. Zero value means the build was not baked with a
// self-hosted channel (official-style build).
var kfReleaseBaseDefault string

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
