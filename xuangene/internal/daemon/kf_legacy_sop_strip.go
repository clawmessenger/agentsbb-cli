package daemon

import "strings"

// 老服务端在 A-1 之前无条件把这套 SOP 追加进 Agent.Instructions。它包含
// `git reset --hard` / `git checkout -B` / `stash pop` 等破坏性命令，而 daemon
// 与 server 独立发版：在「daemon 已新、server 未新」的窗口里，这段文本会原样
// 复活。这个 shim 就是那个窗口里唯一的防线。
const (
	kfLegacySOPHeading = "## Trunk-Based Git 协作规范"
	kfLegacySOPMarker  = "最大连续 rebase+push 重试次数"
	kfLegacySOPEnd     = "无论哪种情况，都不要等待人工介入。"
	// 正常的老 SOP 有近 2KB；低于这个长度只可能是巧合命中的片段。
	kfLegacySOPMinBlock = 200
)

// stripLegacyTrunkSOP removes the legacy trunk SOP that an older server appends
// to an agent's instructions, and reports how many bytes were removed (0 means
// untouched).
//
// Guards, in order:
//  1. gitGuide != "" means the server already owns this text, so a text match
//     can only be a false positive.
//  2. The heading must start a line. The offset-0 case is the common one: an
//     agent without instructions gets the SOP as the whole document, with no
//     blank line in front of it.
//  3. The block must look like the old SOP three independent ways: the marker
//     sentence, a real length, and the closing sentence. The closing sentence is
//     what stops a decoy heading in the middle of a document from deleting the
//     real instructions that follow it.
func stripLegacyTrunkSOP(instructions, gitGuide string) (string, int) {
	if gitGuide != "" {
		return instructions, 0
	}
	idx := strings.LastIndex(instructions, kfLegacySOPHeading)
	if idx < 0 || (idx != 0 && instructions[idx-1] != '\n') {
		return instructions, 0
	}
	block := instructions[idx:]
	if len(block) < kfLegacySOPMinBlock ||
		!strings.Contains(block, kfLegacySOPMarker) ||
		!strings.HasSuffix(strings.TrimSpace(block), kfLegacySOPEnd) {
		return instructions, 0
	}
	stripped := strings.TrimSpace(instructions[:idx])
	return stripped, len(instructions) - len(stripped)
}
