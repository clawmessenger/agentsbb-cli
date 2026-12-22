package main

// 校验人机协同 issue 描述里的「动作」，分两道闸：
//
//  1. 存在性：协议段提到的每条 xuangene 命令，必须能在**本构建**的命令树里解析到。
//  2. 可移植性：每条命令的路径必须落在 agent 侧 CLI 也保证有的白名单
//     （issue get / issue comment add / attachment download）。
//
// 文案本身由 multica 侧 workflow 渲染并生成 testdata/team_protocol/*.txt；
// 跨仓 fixture 漂移由本文件的 TestKfProtocolFixturesChecksum 锁定。

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

const (
	kfProtocolTestIssueID     = "1a2b3c4d-0003-4000-8000-000000000003"
	kfProtocolTestWorkspaceID = "1a2b3c4d-0006-4000-8000-000000000006"
)

func kfProtocolFixtureRead(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "team_protocol", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}

func kfProtocolCommands(text string) []kfProtocolCommand {
	var commands []kfProtocolCommand
	for i, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if !strings.HasPrefix(line, "xuangene ") {
			continue
		}
		fields := strings.Fields(line)
		isHelpHint := false
		for _, field := range fields[1:] {
			if field == "--help" || field == "-h" {
				isHelpHint = true
				break
			}
		}
		if isHelpHint {
			// `xuangene workflow --help` 之类是帮助导航提示，不是可执行动作命令，
			// 不参与命令解析/白名单/必带 --workspace-id 的动作校验。
			continue
		}
		var path []string
		for _, field := range fields[1:] {
			if strings.HasPrefix(field, "-") {
				break
			}
			path = append(path, field)
		}
		if len(path) == 0 {
			continue
		}
		commands = append(commands, kfProtocolCommand{line: i + 1, raw: line, path: path})
	}
	return commands
}

type kfProtocolCommand struct {
	line int
	raw  string
	path []string
}

var kfUpstreamSafeCommandPaths = [][]string{
	{"issue", "get"},
	{"issue", "comment", "add"},
	{"attachment", "download"},
}

var kfKfOnlyCommandPaths = [][]string{
	{"project", "collab", "get"},
	{"workflow", "structure"},
	{"workflow", "message", "send"},
	{"workflow", "message", "reply"},
	{"workflow", "message", "list"},
}

func kfMatchesCommandPrefix(paths [][]string, path []string) bool {
	for _, allowed := range paths {
		if len(path) < len(allowed) {
			continue
		}
		matched := true
		for i, token := range allowed {
			if path[i] != token {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func kfIsUpstreamSafeCommand(path []string) bool {
	return kfMatchesCommandPrefix(kfUpstreamSafeCommandPaths, path)
}

func kfIsAllowedInPointerSection(path []string) bool {
	return kfIsUpstreamSafeCommand(path) || kfMatchesCommandPrefix(kfKfOnlyCommandPaths, path)
}

func kfIsAllowedInHumanCollabDoc(path []string) bool {
	return kfIsUpstreamSafeCommand(path) || kfMatchesCommandPrefix(kfKfOnlyCommandPaths, path)
}

func kfChildCommand(parent *cobra.Command, token string) *cobra.Command {
	for _, child := range parent.Commands() {
		if child.Name() == token {
			return child
		}
		for _, alias := range child.Aliases {
			if alias == token {
				return child
			}
		}
	}
	return nil
}

func kfChildNames(parent *cobra.Command) []string {
	names := make([]string, 0, len(parent.Commands()))
	for _, child := range parent.Commands() {
		if child.Hidden || child.Name() == "help" || child.Name() == "completion" {
			continue
		}
		names = append(names, child.Name())
	}
	return names
}

func kfResolveProtocolCommand(path []string) (*cobra.Command, int, string) {
	current := rootCmd
	matched := 0
	for _, token := range path {
		next := kfChildCommand(current, token)
		if next == nil {
			if current.Runnable() {
				break
			}
			return current, matched, fmt.Sprintf("命令 %q 不存在（命令树 `%s` 下最接近: %v；该层可用: %v）",
				token, current.CommandPath(), current.SuggestionsFor(token), kfChildNames(current))
		}
		current = next
		matched++
	}
	if matched == 0 {
		return current, matched, "没有解析到任何子命令"
	}
	if !current.Runnable() {
		return current, matched, fmt.Sprintf("`%s` 不是可执行命令（只是命令组）", current.CommandPath())
	}
	return current, matched, ""
}

func kfAssertCommandsCarryWorkspace(t *testing.T, text, workspaceID string) {
	t.Helper()
	for _, command := range kfProtocolCommands(text) {
		if !strings.Contains(command.raw, "--workspace-id "+workspaceID) {
			t.Fatalf("第 %d 行的命令缺 --workspace-id %s：\n  %s", command.line, workspaceID, command.raw)
		}
	}
}

func TestHumanCollabProtocol_CommandsExistInCLI(t *testing.T) {
	text := kfProtocolFixtureRead(t, "human_collab_protocol.txt")

	var actionCommand bool
	var contentFile bool
	for _, command := range kfProtocolCommands(text) {
		if len(command.path) >= 4 &&
			command.path[0] == "issue" && command.path[1] == "comment" && command.path[2] == "add" {
			if strings.Contains(command.raw, "--content-file") || strings.Contains(command.raw, "--content") {
				actionCommand = true
			}
			if strings.Contains(command.raw, "--content-file") {
				contentFile = true
			}
		}
	}
	if !actionCommand {
		t.Fatal("协议段必须包含至少一条以 xuangene issue comment add 开头的完整命令（带 --content-file 或 --content）")
	}
	if !contentFile {
		t.Fatal("结束评论必须用 --content-file 发送（--content 会解码反斜杠，JSON 会失效）")
	}
	for _, command := range kfProtocolCommands(text) {
		if strings.Contains(command.raw, "--attachment") && !strings.Contains(command.raw, "--content-file") {
			t.Fatalf("带 --attachment 的评论必须是结束评论（同一条命令带 --content-file）：\n  %s", command.raw)
		}
	}

	for _, command := range kfProtocolCommands(text) {
		if _, _, errMsg := kfResolveProtocolCommand(command.path); errMsg != "" {
			t.Fatalf("协议段第 %d 行：%s\n  %s", command.line, errMsg, command.raw)
		}
	}

	for _, command := range kfProtocolCommands(text) {
		if !kfIsAllowedInHumanCollabDoc(command.path) {
			t.Fatalf("协议段第 %d 行的命令不在允许清单里：\n  %s\n允许：%v + %v",
				command.line, command.raw, kfUpstreamSafeCommandPaths, kfKfOnlyCommandPaths)
		}
	}

	kfAssertCommandsCarryWorkspace(t, text, kfProtocolTestWorkspaceID)
}

func TestHumanCollabProtocol_CommandResolverRejectsUnknown(t *testing.T) {
	if _, _, errMsg := kfResolveProtocolCommand([]string{"issue", "comment", "ad"}); errMsg == "" {
		t.Fatal("resolver must reject a misspelled command path (issue comment ad)")
	}
	if kfIsUpstreamSafeCommand([]string{"task", "list"}) {
		t.Fatal("whitelist must reject task list: it only exists in the KF build, agent CLIs may be upstream")
	}
	if !kfIsUpstreamSafeCommand([]string{"issue", "comment", "add"}) {
		t.Fatal("whitelist must accept issue comment add")
	}
	if kfIsUpstreamSafeCommand([]string{"project", "collab", "get"}) {
		t.Fatal("project collab get must not be listed as upstream-safe")
	}
	if !kfIsAllowedInPointerSection([]string{"project", "collab", "get"}) {
		t.Fatal("pointer whitelist must accept project collab get")
	}
	for _, path := range [][]string{
		{"workflow", "structure"},
		{"workflow", "message", "send"},
		{"workflow", "message", "reply"},
		{"workflow", "message", "list"},
	} {
		if kfIsUpstreamSafeCommand(path) {
			t.Fatalf("%v must not be listed as upstream-safe", path)
		}
		if !kfIsAllowedInHumanCollabDoc(path) {
			t.Fatalf("human-collab doc whitelist must accept %v", path)
		}
	}
}

func TestHumanCollabPointer_CommandsExistAndPortable(t *testing.T) {
	text := kfProtocolFixtureRead(t, "project_collab_pointer.txt")
	commands := kfProtocolCommands(text)
	if len(commands) != 1 {
		t.Fatalf("pointer section must carry exactly one command (不要在描述里加第二条命令，白名单会继续膨胀), got %d:\n%s",
			len(commands), text)
	}

	for _, command := range commands {
		if _, _, errMsg := kfResolveProtocolCommand(command.path); errMsg != "" {
			t.Fatalf("指针节第 %d 行：%s\n  %s", command.line, errMsg, command.raw)
		}
	}

	for _, command := range commands {
		if !kfIsAllowedInPointerSection(command.path) {
			t.Fatalf("指针节第 %d 行的命令不在允许清单里：\n  %s\n允许：%v + %v",
				command.line, command.raw, kfUpstreamSafeCommandPaths, kfKfOnlyCommandPaths)
		}
	}

	if !strings.Contains(text, kfProtocolTestIssueID) {
		t.Fatalf("pointer section must embed the real project id verbatim:\n%s", text)
	}

	kfAssertCommandsCarryWorkspace(t, text, kfProtocolTestWorkspaceID)
}

func TestHumanCollabTeamProtocol_CommandsExistAndPortable(t *testing.T) {
	text := kfProtocolFixtureRead(t, "human_collab_team_protocol.txt")
	commands := kfProtocolCommands(text)
	if len(commands) == 0 {
		t.Fatalf("team protocol must contain executable xuangene commands:\n%s", text)
	}
	seen := map[string]bool{
		"workflow structure":    false,
		"workflow message send": false,
	}
	for _, command := range commands {
		if _, _, errMsg := kfResolveProtocolCommand(command.path); errMsg != "" {
			t.Fatalf("团队协作节第 %d 行：%s\n  %s", command.line, errMsg, command.raw)
		}
		if !kfIsAllowedInHumanCollabDoc(command.path) {
			t.Fatalf("团队协作节第 %d 行的命令不在允许清单里：\n  %s\n允许：%v + %v",
				command.line, command.raw, kfUpstreamSafeCommandPaths, kfKfOnlyCommandPaths)
		}
		for key := range seen {
			if strings.HasPrefix(strings.Join(command.path, " "), key) {
				seen[key] = true
			}
		}
	}
	for key, ok := range seen {
		if !ok {
			t.Fatalf("team protocol must mention %s:\n%s", key, text)
		}
	}
	kfAssertCommandsCarryWorkspace(t, text, kfProtocolTestWorkspaceID)
}

func TestAgentMessageInjectText_CommandsExistAndPortable(t *testing.T) {
	text := kfProtocolFixtureRead(t, "agent_message_inject_text.txt")
	commands := kfProtocolCommands(text)
	if len(commands) == 0 {
		t.Fatalf("inject text must contain an executable xuangene command:\n%s", text)
	}
	for _, command := range commands {
		if _, _, errMsg := kfResolveProtocolCommand(command.path); errMsg != "" {
			t.Fatalf("注入文案第 %d 行：%s\n  %s", command.line, errMsg, command.raw)
		}
		if !kfIsAllowedInHumanCollabDoc(command.path) {
			t.Fatalf("注入文案第 %d 行的命令不在允许清单里：\n  %s\n允许：%v + %v",
				command.line, command.raw, kfUpstreamSafeCommandPaths, kfKfOnlyCommandPaths)
		}
	}
	if !strings.Contains(text, "xuangene workflow message reply") {
		t.Fatalf("inject text must carry the reply command:\n%s", text)
	}
	kfAssertCommandsCarryWorkspace(t, text, kfProtocolTestWorkspaceID)
}

func TestKfProtocolFixturesChecksum(t *testing.T) {
	want := map[string]string{
		"agent_message_inject_text.txt":  "3ae67d47f84b1b77eb3a520bb4ed6cdc95b0ae29f56a42486c898fe554e77e3c",
		"human_collab_protocol.txt":      "60e85bda5ba6b2d6e6a8430118d965f912541811c344da4778f27222c6e989f3",
		"human_collab_team_protocol.txt": "869eda6a5f6f7293e816958e5683d8f6da09733f29c9eeec1052ae6146e3fb48",
		"project_collab_pointer.txt":     "ea7a8dfda2ea01e1c704d7707bbbf070d95b3a5bef00cf647a71d01c47a0997c",
	}
	for name, wantSum := range want {
		sum := sha256.Sum256([]byte(kfProtocolFixtureRead(t, name)))
		if got := hex.EncodeToString(sum[:]); got != wantSum {
			t.Errorf("%s sha256 = %s, want %s", name, got, wantSum)
		}
	}
}
