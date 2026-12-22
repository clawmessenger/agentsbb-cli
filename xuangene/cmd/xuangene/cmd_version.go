package main

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"

	"github.com/spf13/cobra"

	// === KF-BEGIN (1d4e8a26-3b57-4c68-9f70-2a5b7c9e3d18) ===
	"github.com/xuangene/xuangene/server/internal/cli"
	// === KF-END (2e5f9b37-4c68-4d79-a081-3b6c8d0f4e29) ===
)

func init() {
	versionCmd.Flags().String("output", "text", "Output format: text or json")
}

var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "Print version information",
	RunE:  runVersion,
}

func runVersion(cmd *cobra.Command, _ []string) error {
	output, _ := cmd.Flags().GetString("output")

	if output == "json" {
		// === KF-BEGIN (3f6a1c48-5d79-4e80-b192-4c7d9e1a5f30) ===
		// 文档构造在 cli：build_dirty_inputs 的解析（非法值硬失败）与 version
		// 字段处于同一个测试面；键缺失 = 不是打包脚本产的。
		doc, err := cli.KfVersionDoc(version, commit, date)
		if err != nil {
			return err
		}
		// === KF-END (4a7b2d59-6e80-4f91-c2a3-5d8e0f2b6a41) ===
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		// === KF-BEGIN (5b8c3e6a-7f91-4a02-d3b4-6e9f1a3c7b52) ===
		return enc.Encode(doc)
		// === KF-END (6c9d4f7b-80a2-4b13-e4c5-7f0a2b4d8c63) ===
	}

	fmt.Printf("xuangene %s (commit: %s, built: %s)\n", version, commit, date)
	fmt.Printf("go: %s, os/arch: %s/%s\n", runtime.Version(), runtime.GOOS, runtime.GOARCH)
	return nil
}
