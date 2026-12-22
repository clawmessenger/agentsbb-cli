// Package repoprompt renders the ## Repositories prompt section.
//
// 只有一份实现：daemon 用它写 AGENTS.md，服务端用它生成 /collab 的预览，
// 两边的输出因此不可能漂移。
package repoprompt

import (
	"fmt"
	"strings"
)

// Repo is one repository line. Mode is "trunk_based" or "feature_branch";
// SharedBranch 只在该仓库处于 trunk 模式时渲染。
type Repo struct {
	URL          string
	Description  string
	Ref          string
	Mode         string
	SharedBranch string
}

// Section 返回整段 "## Repositories" 文本；没有仓库时返回空串。
func Section(repos []Repo) string {
	if len(repos) == 0 {
		return ""
	}

	// One neutral intro for every combination. A project-level claim ("this
	// project uses Trunk-Based Git collaboration") is false as soon as one repo
	// diverges, and pointing at a guide section is a dangling reference on the
	// paths that inject no guide. The per-repo mode label below is the only
	// place that may state a branch.
	//
	// The checkout line stays here because it is the only pointer a task without
	// a project gets: workspace-level repos and chat sessions have no guide
	// section, so a bare URL list would leave the agent with no way to fetch it.
	var b strings.Builder
	b.WriteString("## Repositories\n\n")
	b.WriteString("Available repositories for this task:\n\n")
	b.WriteString("Fetch one with `xuangene repo checkout <url>` (idempotent). Add `--ref <branch-or-sha>` when a task or handoff names an exact revision.\n\n")

	for _, repo := range repos {
		line := fmt.Sprintf("- %s", repo.URL)
		if repo.Description != "" {
			line += fmt.Sprintf(" — %s", repo.Description)
		}
		// ref 在描述之后、模式标签之前：它是「这个仓库取哪个修订」的补语，
		// 放到模式标签后面会被读成共享分支的属性。
		if repo.Ref != "" {
			line += fmt.Sprintf(" [ref: %s]", repo.Ref)
		}
		if repo.Mode == "trunk_based" && repo.SharedBranch != "" {
			line += fmt.Sprintf(" [trunk-based, shared branch: %s]", repo.SharedBranch)
		} else if repo.Mode == "trunk_based" {
			line += " [trunk-based]"
		}
		b.WriteString(line + "\n")
	}
	b.WriteString("\n")
	return b.String()
}
