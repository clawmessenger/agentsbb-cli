package main

// `xuangene update --manifest --output json`：犇马面板装/升级 CLI 的唯一
// 数据源（设计 §13.6）。只读，不下载产物。

import (
	"fmt"
	"os"

	"github.com/xuangene/xuangene/server/internal/cli"
)

// 由 cmd_update.go 的 init 绑定到 --manifest。
var kfUpdateManifest bool

// 注入点：测试里替换，不碰网络。
var kfReleaseManifest = cli.KfBuildReleaseManifest

func kfRunUpdateManifest(output string) error {
	doc := kfReleaseManifest()
	if output == "json" {
		if err := cli.PrintJSON(os.Stdout, doc); err != nil {
			return err
		}
	}
	if !doc.OK {
		// code/message 已经在 JSON 里；文本模式只有这一行。
		fmt.Fprintf(os.Stderr, "%s: %s\n", doc.Code, doc.Message)
		return errSilent
	}
	if output == "json" {
		return nil
	}
	fmt.Fprintf(os.Stdout, "Version: %s\nChannel: %s\n", doc.Version, doc.Channel)
	for _, a := range doc.Artifacts {
		fmt.Fprintf(os.Stdout, "%s/%s\t%s\t%s\t%s\n", a.OS, a.Arch, a.Format, a.SHA256, a.URL)
	}
	return nil
}
