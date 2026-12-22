package execenv

import (
	"strings"
	"testing"
)

// 协作 tab 二期：项目记忆段（AgentWiki + 团队规范）在 brief 里的位置。
//
// 顺序是验收硬指标：Git Collaboration → AgentWiki Memory → Team Norms →
// Working Directory。用标题下标断言相对顺序，Contains 证明不了先后。

const (
	kfWikiSection  = "## AgentWiki Memory\n\n- Base URL: https://wiki.example.com\n- Space ID: space-1"
	kfNormsSection = "## Team Norms\n\n先写测试再写实现。\n\n与任务指令冲突时，以任务指令为准，并把冲突点写进任务回复。"
)

func kfProjectMemoryCtx() TaskContextForEnv {
	return TaskContextForEnv{
		IssueID:            "11111111-2222-3333-4444-555555555555",
		ProjectID:          "22222222-3333-4444-5555-666666666666",
		GitGuide:           "## Git Collaboration\n\n共享分支 dev。\n",
		ProjectMemory:      []string{kfWikiSection, kfNormsSection},
		LocalDirectoryMode: "in_place",
	}
}

func TestProjectMemoryRendersBetweenGitGuideAndWorkingDirectory(t *testing.T) {
	t.Parallel()

	s := buildMetaSkillContent("claude", kfProjectMemoryCtx())

	git := strings.Index(s, "## Git Collaboration")
	wiki := strings.Index(s, "## AgentWiki Memory")
	norms := strings.Index(s, "## Team Norms")
	work := strings.Index(s, "## Working Directory")
	if git < 0 || wiki < 0 || norms < 0 || work < 0 {
		t.Fatalf("a section is missing (git=%d wiki=%d norms=%d work=%d)\n---\n%s", git, wiki, norms, work, s)
	}
	if !(git < wiki && wiki < norms && norms < work) {
		t.Fatalf("section order wrong (git=%d wiki=%d norms=%d work=%d)\n---\n%s", git, wiki, norms, work, s)
	}

	// 段与段之间恰好一个空行，且整段逐字出现（服务端生成、daemon 原样输出）。
	want := kfWikiSection + "\n\n" + kfNormsSection + "\n\n"
	if !strings.Contains(s, want) {
		t.Fatalf("memory sections are not rendered verbatim with one blank line between\n---\n%s", s)
	}
}

// 关掉 Git 规范总开关（GitGuide 为空）时，两段记忆仍必须出现——它们没有
// 拼进 git_guide，这一点是验收要单独验的。
func TestProjectMemorySurvivesGitGuideSwitchOff(t *testing.T) {
	t.Parallel()

	ctx := kfProjectMemoryCtx()
	ctx.GitGuide = ""
	s := buildMetaSkillContent("claude", ctx)

	if strings.Contains(s, "## Git Collaboration") {
		t.Fatalf("GitGuide was empty but the section still rendered\n---\n%s", s)
	}
	if !strings.Contains(s, kfWikiSection) || !strings.Contains(s, kfNormsSection) {
		t.Fatalf("memory sections disappeared with the Git guide off\n---\n%s", s)
	}
}

// 未配置时连空标题都不产生（不留壳）。
func TestProjectMemoryUnsetRendersNoHeadings(t *testing.T) {
	t.Parallel()

	ctx := kfProjectMemoryCtx()
	ctx.GitGuide = ""
	ctx.ProjectMemory = nil
	s := buildMetaSkillContent("claude", ctx)

	for _, heading := range []string{"## AgentWiki Memory", "## Team Norms", "## Git Collaboration"} {
		if strings.Contains(s, heading) {
			t.Fatalf("%q rendered from an unconfigured project\n---\n%s", heading, s)
		}
	}
}

// 只配了一段的项目不产生另一段的标题。
func TestProjectMemorySingleSectionOmitsTheOtherHeading(t *testing.T) {
	t.Parallel()

	ctx := kfProjectMemoryCtx()
	ctx.ProjectMemory = []string{kfNormsSection}
	s := buildMetaSkillContent("claude", ctx)

	if strings.Contains(s, "## AgentWiki Memory") {
		t.Fatalf("AgentWiki heading rendered without configuration\n---\n%s", s)
	}
	if !strings.Contains(s, kfNormsSection) {
		t.Fatalf("Team Norms section missing\n---\n%s", s)
	}
}
