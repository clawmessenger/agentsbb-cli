package cli

// 构建痕迹：打包时 xuangene/ module 根目录下有多少脏条目（设计门槛 ④）。
// 它只是痕迹，不是闸——脏树能否发布由打包脚本的警告和 CI 的 goreleaser
// validate 决定。

import (
	"fmt"
	"runtime"
	"strconv"
)

// kfBuildDirtyInputs 由 scripts/kf_package_cli.ps1 通过
//
//	-X github.com/xuangene/xuangene/server/internal/cli.kfBuildDirtyInputs=<n>
//
// 注入。空串表示这个二进制不是打包脚本产的（手工 go build / CI goreleaser
// 都不会设它）——「键不存在」本身就是信息。
var kfBuildDirtyInputs string

// KfBuildDirtyInputs 解析注入值。present=false 表示未注入；非空但不是非负
// 整数时返回错误，绝不回落成 0：非法值看起来「有值」，回落成 0 会造出比缺失
// 更隐蔽的假绿。
func KfBuildDirtyInputs() (n int, present bool, err error) {
	if kfBuildDirtyInputs == "" {
		return 0, false, nil
	}
	parsed, convErr := strconv.Atoi(kfBuildDirtyInputs)
	if convErr != nil || parsed < 0 {
		return 0, false, fmt.Errorf("invalid build_dirty_inputs %q: want a non-negative integer", kfBuildDirtyInputs)
	}
	return parsed, true, nil
}

// KfVersionDoc 是 `version --output json` 的文档。构建痕迹只在打包脚本注入
// 时出现，缺键时不要补默认值。
func KfVersionDoc(version, commit, date string) (map[string]any, error) {
	doc := map[string]any{
		"version": version,
		"commit":  commit,
		"date":    date,
		"go":      runtime.Version(),
		"os":      runtime.GOOS,
		"arch":    runtime.GOARCH,
	}
	dirty, present, err := KfBuildDirtyInputs()
	if err != nil {
		return nil, err
	}
	if present {
		doc["build_dirty_inputs"] = dirty
	}
	return doc, nil
}
