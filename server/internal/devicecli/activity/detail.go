package activity

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
)

const (
	MaxSteps             = 20
	DetailMaxChars       = 120
	InputDetailMaxChars  = 2000
	OutputDetailMaxChars = 1500
)

var detailKeys = []string{
	"query", "command", "cmd", "file_path", "filePath", "path",
	"url", "pattern", "description", "prompt", "text", "input",
}

type toolLabel struct {
	kind  Kind
	label string
}

var toolLabels = map[string]toolLabel{
	"websearch":         {KindSearch, "联网搜索"},
	"web_search":        {KindSearch, "联网搜索"},
	"search":            {KindSearch, "联网搜索"},
	"webfetch":          {KindFetch, "抓取网页"},
	"web_fetch":         {KindFetch, "抓取网页"},
	"fetch":             {KindFetch, "抓取网页"},
	"bash":              {KindCommand, "执行命令"},
	"terminal":          {KindCommand, "执行命令"},
	"shell":             {KindCommand, "执行命令"},
	"execute_code":      {KindCommand, "执行代码"},
	"command_execution": {KindCommand, "执行命令"},
	"exec_command":      {KindCommand, "执行命令"},
	"read":              {KindFile, "读取文件"},
	"read_file":         {KindFile, "读取文件"},
	"write":             {KindFile, "写入文件"},
	"write_file":        {KindFile, "写入文件"},
	"search_files":      {KindFile, "搜索内容"},
	"web_extract":       {KindFetch, "抓取网页"},
	"browser_navigate":  {KindFetch, "打开网页"},
	"edit":              {KindFile, "编辑文件"},
	"multiedit":         {KindFile, "编辑文件"},
	"notebookedit":      {KindFile, "编辑文件"},
	"file_change":       {KindFile, "修改文件"},
	"glob":              {KindFile, "查找文件"},
	"ls":                {KindFile, "列出目录"},
	"list":              {KindFile, "列出目录"},
	"grep":              {KindFile, "搜索内容"},
	"patch":             {KindFile, "编辑文件"},
	"task":              {KindTool, "子任务"},
	"todowrite":         {KindTool, "更新待办"},
	"todo_list":         {KindTool, "更新待办"},
	"mcp_tool_call":     {KindTool, "MCP 工具"},
}

func ClassifyTool(name string) (Kind, string) {
	key := strings.ToLower(strings.TrimSpace(name))
	if known, ok := toolLabels[key]; ok {
		return known.kind, known.label
	}
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		trimmed = "工具"
	}
	return KindTool, trimmed
}

func clipSummary(value string) string {
	oneLine := strings.Join(strings.Fields(value), " ")
	runes := []rune(oneLine)
	if len(runes) <= DetailMaxChars {
		return oneLine
	}
	return string(runes[:DetailMaxChars-1]) + "…"
}

func clipDetail(value string, max int) string {
	normalized := strings.ReplaceAll(value, "\r\n", "\n")
	normalized = multiNewlinePattern.ReplaceAllString(normalized, "\n\n")
	normalized = strings.TrimSpace(normalized)
	runes := []rune(normalized)
	if len(runes) <= max {
		return normalized
	}
	return string(runes[:max-1]) + "…"
}

var multiNewlinePattern = regexp.MustCompile("\n{3,}")

func marshalCompact(value interface{}) string {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return ""
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

func marshalPretty(value interface{}) string {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		return ""
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

func asRecord(value interface{}) map[string]interface{} {
	rec, _ := value.(map[string]interface{})
	return rec
}

func asArray(value interface{}) []interface{} {
	arr, _ := value.([]interface{})
	return arr
}

func asStringValue(value interface{}) string {
	text, _ := value.(string)
	return text
}

func summarizeToolInputDetail(input interface{}) string {
	if text, ok := input.(string); ok {
		if strings.TrimSpace(text) != "" {
			return clipDetail(text, InputDetailMaxChars)
		}
		return ""
	}
	rec := asRecord(input)
	if rec == nil {
		return ""
	}
	for _, key := range detailKeys {
		value, exists := rec[key]
		if !exists {
			continue
		}
		if text, ok := value.(string); ok && strings.TrimSpace(text) != "" {
			return clipDetail(text, InputDetailMaxChars)
		}
		if arr := asArray(value); arr != nil && len(arr) > 0 {
			parts := make([]string, 0, len(arr))
			for _, item := range arr {
				if text, ok := item.(string); ok {
					parts = append(parts, text)
				} else {
					parts = append(parts, marshalCompact(item))
				}
			}
			joined := strings.Join(parts, "\n")
			if strings.TrimSpace(joined) != "" {
				return clipDetail(joined, InputDetailMaxChars)
			}
		}
		if nested := asRecord(value); nested != nil {
			return clipDetail(marshalPretty(nested), InputDetailMaxChars)
		}
	}
	pretty := marshalPretty(rec)
	if pretty == "{}" {
		return ""
	}
	return clipDetail(pretty, InputDetailMaxChars)
}

func summarizeToolResultDetail(content interface{}) string {
	if text, ok := content.(string); ok {
		if strings.TrimSpace(text) != "" {
			return clipDetail(text, OutputDetailMaxChars)
		}
		return ""
	}
	if arr, ok := content.([]interface{}); ok {
		texts := make([]string, 0, len(arr))
		for _, item := range arr {
			if text, ok := item.(string); ok {
				if text != "" {
					texts = append(texts, text)
				}
				continue
			}
			if rec := asRecord(item); rec != nil {
				if text, ok := rec["text"].(string); ok && text != "" {
					texts = append(texts, text)
				}
			}
		}
		joined := strings.Join(texts, "\n")
		if strings.TrimSpace(joined) != "" {
			return clipDetail(joined, OutputDetailMaxChars)
		}
		return ""
	}
	if rec := asRecord(content); rec != nil {
		if text, ok := rec["text"].(string); ok && strings.TrimSpace(text) != "" {
			return clipDetail(text, OutputDetailMaxChars)
		}
	}
	return ""
}

func summarizeToolDetail(input interface{}) string {
	if text, ok := input.(string); ok {
		if strings.TrimSpace(text) != "" {
			return clipSummary(text)
		}
		return ""
	}
	rec := asRecord(input)
	if rec == nil {
		return ""
	}
	for _, key := range detailKeys {
		value, exists := rec[key]
		if !exists {
			continue
		}
		if text, ok := value.(string); ok && strings.TrimSpace(text) != "" {
			return clipSummary(text)
		}
		if arr, ok := value.([]interface{}); ok && len(arr) > 0 {
			if first, ok := arr[0].(string); ok {
				return clipSummary(first)
			}
		}
	}
	if changes, ok := rec["changes"].([]interface{}); ok {
		paths := make([]string, 0, len(changes))
		for _, item := range changes {
			change := asRecord(item)
			if change == nil {
				continue
			}
			if path, ok := change["path"].(string); ok && path != "" {
				paths = append(paths, path)
			}
		}
		if len(paths) > 0 {
			return clipSummary(strings.Join(paths, "、"))
		}
	}
	return ""
}
