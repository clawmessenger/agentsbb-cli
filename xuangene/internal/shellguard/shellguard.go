package shellguard

import (
	"fmt"
	"regexp"
	"strings"
)

// ShellSecurityLevel controls how destructive shell commands are handled.
type ShellSecurityLevel string

const (
	ShellSecurityLevelStrict          ShellSecurityLevel = "strict"
	ShellSecurityLevelAllow           ShellSecurityLevel = "allow"
	ShellSecurityLevelRequireApproval ShellSecurityLevel = "require_approval"
)

// ShellSecurityLevelFromString normalizes an input value to a known level.
// Unknown values default to strict for safety.
func ShellSecurityLevelFromString(s string) ShellSecurityLevel {
	switch s {
	case "allow":
		return ShellSecurityLevelAllow
	case "require_approval":
		return ShellSecurityLevelRequireApproval
	default:
		return ShellSecurityLevelStrict
	}
}

// dangerousPatterns 匹配破坏性 shell 命令。匹配前先 strip 掉字符串字面量、
// here-string、heredoc 和注释,只在"命令位置"检测,避免误杀字符串/注释中的
// 英文单词(如 echo "shutdown complete"、jq '.reboot'、# rm old files)。
// 正则全部按小写编写,因为脚本先 ToLower 再匹配。
//
// 设计依据：脚本产出只写 ./output.json 和 ./outputs/，任务结束后
// daemon 自动清理整个工作目录，因此脚本不需要删除任何东西——
// 出现删除命令即可疑。本清单防的是误操作和 AI 失控，不防蓄意攻击。
//
// 各类别：
//   - 删除类：全拦（rm/rmdir/unlink/del/erase/remove-item/rd）
//   - 关机重启类：shutdown/reboot/halt/poweroff/init 0|6/stop-computer/restart-computer
//   - 磁盘/分区类：mkfs/fdisk/parted/format-volume/clear-disk/diskpart/format X:
//   - 引导/注册表根类：bcdedit/reg delete hklm|hkey_local_machine
//   - 下载并执行类：curl|sh、wget|bash、invoke-expression、iex、eval $(curl/wget)
//   - fork bomb：:(){ :|:& };: 模式
type DangerousPattern struct {
	Re       *regexp.Regexp
	Category string
}

type DangerousItem struct {
	Text     string `json:"text"`
	Category string `json:"category"`
}

var shellDangerousPatterns = []DangerousPattern{
	// 删除类（全拦：脚本无需删除，工作目录由系统自动清理）
	{Re: regexp.MustCompile(`\brm\b`), Category: "删除/清空类"},
	{Re: regexp.MustCompile(`\brmdir\b`), Category: "删除/清空类"},
	{Re: regexp.MustCompile(`\bunlink\b`), Category: "删除/清空类"},
	{Re: regexp.MustCompile(`\bdel\s`), Category: "删除/清空类"},         // 要求后跟空白,避免误杀 del_value 等变量名
	{Re: regexp.MustCompile(`\berase\s`), Category: "删除/清空类"},       // 要求后跟空白,避免误杀 erase_policy 等单词
	{Re: regexp.MustCompile(`\bremove-item\b`), Category: "删除/清空类"}, // 加 \b 边界,避免误杀 my-remove-item
	{Re: regexp.MustCompile(`\brd\s+/s`), Category: "删除/清空类"},

	// 关机/重启类
	{Re: regexp.MustCompile(`\bshutdown\b`), Category: "关机/重启类"},
	{Re: regexp.MustCompile(`\breboot\b`), Category: "关机/重启类"},
	{Re: regexp.MustCompile(`\bhalt\b`), Category: "关机/重启类"},
	{Re: regexp.MustCompile(`\bpoweroff\b`), Category: "关机/重启类"},
	{Re: regexp.MustCompile(`\binit\s+0\b`), Category: "关机/重启类"},
	{Re: regexp.MustCompile(`\binit\s+6\b`), Category: "关机/重启类"},
	{Re: regexp.MustCompile(`\bstop-computer\b`), Category: "关机/重启类"},
	{Re: regexp.MustCompile(`\brestart-computer\b`), Category: "关机/重启类"},

	// 磁盘/分区类
	{Re: regexp.MustCompile(`\bmkfs\b`), Category: "磁盘/分区类"},
	{Re: regexp.MustCompile(`\bfdisk\b`), Category: "磁盘/分区类"},
	{Re: regexp.MustCompile(`\bparted\b`), Category: "磁盘/分区类"},
	{Re: regexp.MustCompile(`\bformat-volume\b`), Category: "磁盘/分区类"},
	{Re: regexp.MustCompile(`\bclear-disk\b`), Category: "磁盘/分区类"},
	{Re: regexp.MustCompile(`\bdiskpart\b`), Category: "磁盘/分区类"},
	{Re: regexp.MustCompile(`format\s+[a-z]:`), Category: "磁盘/分区类"},

	// 系统引导/注册表根类
	{Re: regexp.MustCompile(`\bbcdedit\b`), Category: "系统引导/注册表根类"},
	{Re: regexp.MustCompile(`reg\s+delete\s+(hklm|hkey_local_machine)`), Category: "系统引导/注册表根类"},

	// 下载并执行类（注意：只拦"下载+管道执行"，单纯下载文件不拦）
	{Re: regexp.MustCompile(`curl.*\|\s*(sh|bash)`), Category: "下载并执行类"},
	{Re: regexp.MustCompile(`wget.*\|\s*(sh|bash)`), Category: "下载并执行类"},
	{Re: regexp.MustCompile(`\binvoke-expression\b`), Category: "下载并执行类"},
	{Re: regexp.MustCompile(`\biex\b`), Category: "下载并执行类"}, // iex 是 Invoke-Expression 别名,全拦
	{Re: regexp.MustCompile(`eval\s*\$\(\s*(curl|wget)`), Category: "下载并执行类"},

	// fork bomb
	{Re: regexp.MustCompile(`:\s*\(\s*\)\s*\{.*:\s*\|.*\}`), Category: "fork bomb / 系统破坏类"},
}

// stripCommentsAndStrings removes string literals, here-strings, heredocs,
// and comments from a shell/PowerShell script, leaving only command-position
// text. This prevents false positives where dangerous keywords appear inside
// string content or comments (e.g. echo "shutdown complete", jq '.reboot').
//
// Handled constructs:
//   - Single-quoted strings: '...'
//   - Double-quoted strings: "..." (with \` and \ escape handling)
//   - PowerShell here-strings: @"..."@ and @'...'@
//   - Bash heredocs: <<DELIM ... DELIM and <<-DELIM ... DELIM
//   - Comments: # to end of line (only when # is at start of token)
//
// NOT handled (accepted boundary): PowerShell multi-line <# ... #> block comments.
// These are rare in generated scripts; if needed, can be added later.
func stripCommentsAndStrings(script string) string {
	var b strings.Builder
	i := 0
	n := len(script)
	for i < n {
		// PowerShell here-string: @"..."@ or @'...'@
		if i+1 < n && script[i] == '@' && (script[i+1] == '"' || script[i+1] == '\'') {
			closeMarker := string(script[i+1]) + "@"
			pos := strings.Index(script[i+2:], closeMarker)
			if pos >= 0 {
				i = i + 2 + pos + len(closeMarker)
				continue
			}
			i = n // unterminated, skip rest
			continue
		}

		// Bash heredoc: <<DELIM ... DELIM or <<-DELIM ... DELIM
		if i+1 < n && script[i] == '<' && script[i+1] == '<' {
			j := i + 2
			for j < n && (script[j] == ' ' || script[j] == '\t' || script[j] == '-') {
				j++
			}
			// Extract delimiter (handle quoted delimiters)
			delimStart := j
			if j < n && (script[j] == '\'' || script[j] == '"') {
				qc := script[j]
				j++
				delimStart = j
				for j < n && script[j] != qc {
					j++
				}
			} else {
				for j < n && script[j] != '\n' && script[j] != ' ' && script[j] != '\t' {
					j++
				}
			}
			delim := script[delimStart:j]
			// Skip to end of the opening line
			for j < n && script[j] != '\n' {
				j++
			}
			if j < n {
				j++
			}
			// Find closing line: line containing just delim (possibly with leading whitespace)
			if delim != "" {
				for j < n {
					lineStart := j
					for j < n && script[j] != '\n' {
						j++
					}
					line := strings.TrimSpace(script[lineStart:j])
					if j < n {
						j++ // skip newline
					}
					if line == delim {
						break
					}
				}
			}
			i = j
			continue
		}

		c := script[i]

		switch c {
		case '\'':
			i++
			for i < n && script[i] != '\'' {
				i++
			}
			if i < n {
				i++
			}
			continue
		case '"':
			i++
			for i < n && script[i] != '"' {
				// Handle escape sequences in double-quoted strings
				if (script[i] == '`' || script[i] == '\\') && i+1 < n {
					i += 2
					continue
				}
				i++
			}
			if i < n {
				i++
			}
			continue
		case '#':
			for i < n && script[i] != '\n' {
				i++
			}
			continue
		}

		b.WriteByte(c)
		i++
	}
	return b.String()
}

func ValidateNoDangerousCommands(script string, level ShellSecurityLevel) ([]DangerousItem, error) {
	if level == ShellSecurityLevelAllow {
		return nil, nil
	}
	stripped := stripCommentsAndStrings(script)
	lower := strings.ToLower(stripped)
	var items []DangerousItem
	seen := make(map[string]struct{})
	for _, p := range shellDangerousPatterns {
		if match := p.Re.FindString(lower); match != "" {
			key := match + "|" + p.Category
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			items = append(items, DangerousItem{Text: match, Category: p.Category})
		}
	}
	if level == ShellSecurityLevelStrict && len(items) > 0 {
		return items, fmt.Errorf("脚本被安全检查拦截：检测到破坏性命令 [%s]。请回到智能体重新生成脚本，移除该操作后重试。如确需此操作，请联系管理员。", items[0].Text)
	}
	return items, nil
}
