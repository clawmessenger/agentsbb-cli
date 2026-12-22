// Package agentrun builds agent CLI invocations and will host the Go turn
// execution layer.
package agentrun

import (
	"regexp"
	"strings"
)

var modelRoutePattern = regexp.MustCompile("^([A-Za-z0-9][A-Za-z0-9._-]{0,127})/([A-Za-z0-9][A-Za-z0-9._:-]{0,127})$")

type ModelRoute struct {
	Provider string
	Model    string
}

func SplitModelRoute(route string) (ModelRoute, bool) {
	match := modelRoutePattern.FindStringSubmatch(route)
	if len(match) != 3 {
		return ModelRoute{}, false
	}
	return ModelRoute{Provider: match[1], Model: match[2]}, true
}

var agentHasStrategy = map[string]bool{
	"claude": true, "codex": true, "opencode": true, "openclaw": true, "hermes": true,
	"qwen": true, "codebuddy": true, "pi": true, "omp": true, "kimi": true,
	"traecli": true, "qodercli": true, "qoderclicn": true, "dsh": true, "agy": true,
	"deveco": true, "codearts": true, "mcode": true, "qwenpaw": true, "dim": true,
	"grok": true, "reasonix": true, "zeroclaw": true,
}

func BuildModelArgs(name, model string) []string {
	if name == "codebuddy" {
		return []string{"--port", "0"}
	}
	if name == "kimi" {
		if model == "" {
			return []string{}
		}
		return []string{"-m", model}
	}
	if model == "" {
		return []string{}
	}
	route, hasRoute := SplitModelRoute(model)
	switch name {
	case "qwen", "claude", "agy", "cursor-agent":
		if hasRoute {
			return []string{"--model", route.Model}
		}
		return []string{"--model", model}
	}
	if !agentHasStrategy[name] {
		return []string{}
	}
	switch name {
	case "codex":
		if hasRoute {
			return []string{"-c", "model_provider=" + route.Provider, "-m", route.Model}
		}
		return []string{"-m", model}
	case "hermes":
		if hasRoute {
			return []string{"-m", route.Model, "--provider", route.Provider}
		}
		return []string{"-m", model}
	case "traecli", "qodercli", "qoderclicn":
		return []string{}
	case "pi", "omp":
		return []string{"--model", model}
	case "grok":
		return []string{"-m", GrokCliModelID(model)}
	case "zeroclaw":
		if hasRoute {
			return []string{"-p", route.Provider, "--model", route.Model}
		}
		return []string{"--model", model}
	case "dsh":
		return []string{}
	case "dim", "reasonix":
		return []string{}
	default:
		return []string{"--model", model}
	}
}

func GrokCliModelID(model string) string {
	route, ok := SplitModelRoute(model)
	if !ok {
		return model
	}
	return route.Provider + "-" + route.Model
}

func GrokRouteFromCliModelID(cliID string) (string, bool) {
	raw := strings.TrimSpace(cliID)
	if raw == "" {
		return "", false
	}
	dash := strings.IndexByte(raw, '-')
	if dash < 1 || dash == len(raw)-1 {
		return "", false
	}
	candidate := raw[:dash] + "/" + raw[dash+1:]
	if !modelRoutePattern.MatchString(candidate) {
		return "", false
	}
	return candidate, true
}
