package runtime

import (
	"strings"
	"unicode"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agentrun"
)

type UseModelCommandKind string

const (
	UseModelQuery   UseModelCommandKind = "query"
	UseModelClear   UseModelCommandKind = "clear"
	UseModelSet     UseModelCommandKind = "set"
	UseModelInvalid UseModelCommandKind = "invalid"
)

type UseModelCommand struct {
	Kind  UseModelCommandKind
	Route string
	Arg   string
}

var useModelResetWords = map[string]bool{
	"reset": true, "default": true, "clear": true, "none": true, "auto": true, "-": true, "off": true,
}

func ParseUseModelCommand(text string) *UseModelCommand {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/use-model") {
		return nil
	}
	rest := trimmed[len("/use-model"):]
	if rest != "" {
		first := []rune(rest)[0]
		if !unicode.IsSpace(first) {
			return nil
		}
	}
	arg := strings.TrimSpace(rest)
	if arg == "" {
		return &UseModelCommand{Kind: UseModelQuery}
	}
	if useModelResetWords[strings.ToLower(arg)] {
		return &UseModelCommand{Kind: UseModelClear}
	}
	if _, ok := agentrun.SplitModelRoute(arg); !ok {
		return &UseModelCommand{Kind: UseModelInvalid, Arg: arg}
	}
	return &UseModelCommand{Kind: UseModelSet, Route: arg}
}

func FormatUseModelAck(command *UseModelCommand, current string) string {
	switch command.Kind {
	case UseModelSet:
		return "已切换模型：" + command.Route + "\n仅对你在此节点上的会话生效，下一轮开始使用。"
	case UseModelClear:
		return "已恢复节点默认模型，仅对你在此节点上的会话生效。"
	case UseModelInvalid:
		return "模型要写成 <provider>/<model>，例如 quukk/glm-5.3。收到的是「" + command.Arg + "」。"
	default:
		if current != "" {
			return "当前模型：" + current + "\n发送 /use-model default 可恢复节点默认。"
		}
		return "当前使用节点默认模型。\n发送 /use-model <provider>/<model> 切换，例如 /use-model quukk/glm-5.3。"
	}
}
