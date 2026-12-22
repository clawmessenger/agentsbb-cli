package cards

import (
	"strings"
	"testing"
)

var fence = strings.Repeat(string(byte(96)), 3)

func TestExtractHtmlFence(t *testing.T) {
	text := strings.Join([]string{
		"好的，这是你要的页面：", "", fence + "html", "<h1>Hello</h1>", fence, "", "如需修改请告诉我。",
	}, "\n")
	result := ExtractHtmlFence(text)
	if len(result.Blocks) != 1 || result.Blocks[0] != "<h1>Hello</h1>" {
		t.Fatalf("blocks = %v", result.Blocks)
	}
	if !strings.Contains(result.Rest, "好的，这是你要的页面：") || !strings.Contains(result.Rest, "如需修改请告诉我。") ||
		strings.Contains(result.Rest, "<h1>") {
		t.Fatalf("rest = %q", result.Rest)
	}

	multiple := strings.Join([]string{
		"第一部分：", fence + "html", "<p>one</p>", fence, "第二部分：", fence + "html", "<p>two</p>", fence,
	}, "\n")
	result = ExtractHtmlFence(multiple)
	if len(result.Blocks) != 2 || result.Blocks[0] != "<p>one</p>" || result.Blocks[1] != "<p>two</p>" {
		t.Fatalf("multiple blocks = %v", result.Blocks)
	}
	if !strings.Contains(result.Rest, "第一部分：") || !strings.Contains(result.Rest, "第二部分：") || strings.Contains(result.Rest, "<p>") {
		t.Fatalf("multiple rest = %q", result.Rest)
	}

	js := strings.Join([]string{"代码如下：", fence + "js", "console.log(1)", fence}, "\n")
	result = ExtractHtmlFence(js)
	if len(result.Blocks) != 0 || !strings.Contains(result.Rest, fence+"js") || !strings.Contains(result.Rest, "console.log(1)") {
		t.Fatalf("non-html fence = %+v", result)
	}

	tildes := strings.Join([]string{"~~~html", "<b>x</b>", "~~~", "", "  " + fence + "html", "  <i>y</i>", "  " + fence}, "\n")
	result = ExtractHtmlFence(tildes)
	if len(result.Blocks) != 2 || result.Blocks[0] != "<b>x</b>" || result.Blocks[1] != "<i>y</i>" {
		t.Fatalf("tilde/indented blocks = %v", result.Blocks)
	}

	plain := ExtractHtmlFence("普通回复，没有代码块。")
	if len(plain.Blocks) != 0 || plain.Rest != "普通回复，没有代码块。" {
		t.Fatalf("plain = %+v", plain)
	}
	only := ExtractHtmlFence(fence + "html\n<p>only</p>\n" + fence)
	if len(only.Blocks) != 1 || only.Blocks[0] != "<p>only</p>" || only.Rest != "" {
		t.Fatalf("only html = %+v", only)
	}
	unclosed := ExtractHtmlFence("看这个：\n" + fence + "html\n<p>unclosed</p>")
	if len(unclosed.Blocks) != 1 || unclosed.Blocks[0] != "<p>unclosed</p>" || !strings.Contains(unclosed.Rest, "看这个：") {
		t.Fatalf("unclosed = %+v", unclosed)
	}
}

func TestHtmlCardAndRevisePrompts(t *testing.T) {
	card := BuildHtmlCard("card-1", "说明文字", "<h1>Hi</h1>")
	if card["schema"] != "1.0.0" || card["id"] != "card-1" {
		t.Fatalf("card = %v", card)
	}
	sections := card["sections"].([]interface{})
	md := sections[0].(map[string]interface{})
	html := sections[1].(map[string]interface{})
	input := sections[2].(map[string]interface{})
	if md["kind"] != "markdown" || md["content"] != "说明文字" || html["kind"] != "html" || html["content"] != "<h1>Hi</h1>" {
		t.Fatalf("sections = %v", sections)
	}
	button := input["submitButton"].(map[string]interface{})
	action := button["action"].(map[string]interface{})
	if input["kind"] != "input" || button["id"] != "revise" || button["label"] != "生成新版本" ||
		action["type"] != "custom" || action["kind"] != "html_revise" {
		t.Fatalf("input section = %v", input)
	}
	defaultMd := BuildHtmlCard("card-2", "", "<p>x</p>")["sections"].([]interface{})[0].(map[string]interface{})
	if !strings.Contains(defaultMd["content"].(string), "HTML") {
		t.Fatalf("default markdown = %v", defaultMd)
	}
	prompt := HtmlRevisePrompt("<p>old</p>", "换成蓝色")
	if !strings.Contains(prompt, fence+"html") || !strings.Contains(prompt, "<p>old</p>") ||
		!strings.Contains(prompt, "换成蓝色") || !strings.Contains(prompt, "完整") {
		t.Fatalf("revise prompt = %q", prompt)
	}
	filePrompt := HtmlReviseFromFilePrompt("/tmp/cm-revise-card-1.html", "换成蓝色", 9000)
	if !strings.Contains(filePrompt, "/tmp/cm-revise-card-1.html") || !strings.Contains(filePrompt, "换成蓝色") ||
		!strings.Contains(filePrompt, "9000") || !strings.Contains(filePrompt, "完整") || len(filePrompt) >= 800 {
		t.Fatalf("file prompt = %q", filePrompt)
	}
	noSize := HtmlReviseFromFilePrompt("/tmp/x.html", "加个页脚", 0)
	if strings.Contains(noSize, "字符") || !strings.Contains(noSize, "/tmp/x.html") {
		t.Fatalf("no-size prompt = %q", noSize)
	}
}
