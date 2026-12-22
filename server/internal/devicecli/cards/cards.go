// Package cards extracts fenced HTML from agent replies and builds the
// card_message payloads consumed by the web client.
package cards

import (
	"regexp"
	"strings"
)

type HtmlFenceResult struct {
	Blocks []string
	Rest   string
}

var htmlInfoPattern = regexp.MustCompile("(?i)^html\\b")

func fenceInfo(line string) (char byte, count int, info string, ok bool) {
	trimmed := strings.TrimLeft(line, " \t")
	if len(trimmed) < 3 || (trimmed[0] != byte(96) && trimmed[0] != byte(126)) {
		return 0, 0, "", false
	}
	char = trimmed[0]
	count = 0
	for count < len(trimmed) && trimmed[count] == char {
		count++
	}
	if count < 3 {
		return 0, 0, "", false
	}
	rest := strings.TrimLeft(trimmed[count:], " \t")
	return char, count, strings.TrimRight(rest, " \t"), true
}

func isClosingFence(line string, char byte, count int) bool {
	trimmed := strings.TrimSpace(line)
	if len(trimmed) != count {
		return false
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] != char {
			return false
		}
	}
	return true
}

// ExtractHtmlFence removes fenced html code blocks (3+ backticks or tildes,
// allowing indentation and an unclosed final fence) and returns their bodies
// plus the remaining prose.
func ExtractHtmlFence(text string) HtmlFenceResult {
	if text == "" {
		return HtmlFenceResult{Blocks: []string{}, Rest: ""}
	}
	lines := strings.Split(text, "\n")
	blocks := []string{}
	kept := make([]string, 0, len(lines))
	for i := 0; i < len(lines); {
		char, count, info, ok := fenceInfo(lines[i])
		if !ok || info == "" || !htmlInfoPattern.MatchString(info) {
			kept = append(kept, lines[i])
			i++
			continue
		}
		j := i + 1
		for j < len(lines) && !isClosingFence(lines[j], char, count) {
			j++
		}
		body := strings.TrimSpace(strings.Join(lines[i+1:j], "\n"))
		blocks = append(blocks, body)
		kept = append(kept, "\x00")
		if j < len(lines) {
			i = j + 1
		} else {
			i = len(lines)
		}
	}
	parts := strings.Split(strings.Join(kept, "\n"), "\x00")
	for i, part := range parts {
		part = strings.TrimRight(part, " \t")
		part = strings.TrimPrefix(part, "\n")
		part = strings.TrimSuffix(part, "\n")
		parts[i] = part
	}
	rest := strings.TrimSpace(strings.Join(parts, "\n"))
	return HtmlFenceResult{Blocks: blocks, Rest: rest}
}

func BuildHtmlCard(cardID, markdown, html string) map[string]interface{} {
	if markdown == "" {
		markdown = "已生成 HTML，可在下方预览、查看源码或下载。"
	}
	return map[string]interface{}{
		"schema": "1.0.0",
		"id":     cardID,
		"header": map[string]string{"title": "HTML 预览", "icon": "</>"},
		"sections": []interface{}{
			map[string]interface{}{"kind": "markdown", "content": markdown},
			map[string]interface{}{"kind": "html", "content": html},
			map[string]interface{}{
				"kind": "input", "label": "修改要求", "placeholder": "想怎么改？例如：换成蓝色主题",
				"multiline": true,
				"submitButton": map[string]interface{}{
					"id": "revise", "label": "生成新版本", "variant": "primary",
					"action": map[string]interface{}{"type": "custom", "kind": "html_revise", "payload": map[string]interface{}{}},
				},
			},
		},
	}
}

func HtmlRevisePrompt(html, instruction string) string {
	return strings.Join([]string{
		"你之前生成了一个 HTML 页面，用户要求修改。请根据修改要求输出修改后的完整 HTML。",
		"",
		"【上一版 HTML】",
		"```html",
		html,
		"```",
		"",
		"【修改要求】" + instruction,
		"",
		"要求：",
		"1. 输出修改后的完整 HTML 文档（不要只输出差异）。",
		"2. 用一个 ```html 代码块包裹，不要在代码块外写多余解释。",
	}, "\n")
}

func HtmlReviseFromFilePrompt(htmlPath, instruction string, htmlChars int) string {
	lines := []string{
		"你之前生成了一个 HTML 页面，用户要求修改。上一版页面的源码已存为本地文件，请先读取它，再输出修改后的完整 HTML。",
		"",
		"【上一版 HTML 文件】" + htmlPath,
	}
	if htmlChars > 0 {
		lines = append(lines, "（共 "+itoa(htmlChars)+" 字符，请完整读取，不要只读开头）")
	}
	lines = append(lines,
		"",
		"【修改要求】"+instruction,
		"",
		"要求：",
		"1. 先用文件读取工具打开上面的路径，拿到上一版 HTML 全文。",
		"2. 输出修改后的完整 HTML 文档（不要只输出差异，也不要省略未改动的部分）。",
		"3. 用一个 ```html 代码块包裹，不要在代码块外写多余解释。",
	)
	return strings.Join(lines, "\n")
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	sign := ""
	if n < 0 {
		sign = "-"
		n = -n
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return sign + string(digits)
}
