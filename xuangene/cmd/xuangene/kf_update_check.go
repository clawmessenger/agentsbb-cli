package main

// 犇马工作台的只读更新检查（设计 §13.3、实施计划 Task 2）。
// 面板按 reason 出文案，不跨命令拼信息、不自己比版本号。

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/xuangene/xuangene/server/internal/cli"
)

// 由 cmd_update.go 的 init 绑定到 --check / --output。
var (
	kfUpdateCheck  bool
	kfUpdateOutput string
)

// kfRunUpdateCheck 是 --check 的全部行为：只读、不下载、不启 daemon、
// 不改任何状态。成功失败都以一个自包含的 JSON 回答（失败时非零退出码）。
func kfRunUpdateCheck(output string) error {
	build := kfBuildKind(version)
	current := strings.TrimPrefix(version, "v")
	channel := cli.KfReleaseChannel()

	// dev 构建连网络都不碰：否则开发者本地构建会被正式版覆盖。
	if build == "dev" {
		return kfPrintUpdateCheck(output, map[string]any{
			"ok":               true,
			"build":            "dev",
			"channel":          channel,
			"current":          current,
			"latest":           nil,
			"update_available": false,
			"reason":           "dev-build",
		})
	}

	release, err := fetchLatestRelease()
	latest := ""
	if release != nil {
		latest = strings.TrimPrefix(release.TagName, "v")
	}
	if err == nil && latest == "" {
		// 渠道回了 200 但没给版本标签：这是检查失败，不是「已最新」。
		err = fmt.Errorf("release channel returned no version tag")
	}
	if err != nil {
		if output == "json" {
			if printErr := cli.PrintJSON(os.Stdout, map[string]any{
				"ok":      false,
				"code":    "release-check-failed",
				"message": err.Error(),
				"reason":  "check-failed",
				"channel": channel,
			}); printErr != nil {
				return printErr
			}
		}
		fmt.Fprintf(os.Stderr, "Could not check for updates: %v\n", err)
		return errSilent
	}

	// 数值比较，不是字符串判等：0.4.37 == 0.4.37.0，0.4.37.1 > 0.4.37。
	// 两种段数是故意并存的（1.1.7 与打包的 v0.4.37.1），字符串判等会把
	// 「落后」和「领先」都判成可更新，点下去就是降级。
	available := kfCompareVersions(latest, current) > 0
	reason := "up-to-date"
	if available {
		reason = "newer-available"
	}
	return kfPrintUpdateCheck(output, map[string]any{
		"ok":               true,
		"build":            build,
		"channel":          channel,
		"current":          current,
		"latest":           latest,
		"update_available": available,
		"reason":           reason,
	})
}

func kfPrintUpdateCheck(output string, doc map[string]any) error {
	if output == "json" {
		return cli.PrintJSON(os.Stdout, doc)
	}

	current, _ := doc["current"].(string)
	fmt.Fprintf(os.Stdout, "Current version: %s\n", current)
	if latest, _ := doc["latest"].(string); latest != "" {
		fmt.Fprintf(os.Stdout, "Latest version:  %s\n", latest)
	}
	switch doc["reason"] {
	case "dev-build":
		fmt.Fprintln(os.Stdout, "Dev build: update checks are disabled.")
	case "newer-available":
		fmt.Fprintln(os.Stdout, "Update available. Run 'xuangene update' to install it.")
	default:
		fmt.Fprintln(os.Stdout, "Already up to date.")
	}
	return nil
}

// kfCompareVersions 按段转整数比较，缺段补 0。返回值同 strings.Compare：
// -1 / 0 / 1。
func kfCompareVersions(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) || i < len(bs); i++ {
		av, bv := kfVersionSegment(as, i), kfVersionSegment(bs, i)
		if av != bv {
			if av < bv {
				return -1
			}
			return 1
		}
	}
	return 0
}

func kfVersionSegment(parts []string, i int) int {
	if i >= len(parts) {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(parts[i]))
	if err != nil {
		return 0
	}
	return n
}
