// Package modelcatalog implements the device-side model catalog responder
// (discussion_model_catalog_request / response v2). It mirrors the CLI-side
// discovery in packages/agentsbb-cli/src/model-catalog.ts.
package modelcatalog

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agentrun"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agentstream"
)

type Model struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type Provider struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	Models []Model `json:"models"`
}

type Catalog struct {
	DefaultModel *string    `json:"defaultModel"`
	Providers    []Provider `json:"providers"`
}

func EmptyCatalog() Catalog { return Catalog{Providers: []Provider{}} }

const (
	maxProviders       = 64
	maxModelsPerProv   = 500
	maxLinesScanned    = 32000
	defaultCacheTTL    = 5 * time.Minute
	emptyCatalogTTL    = 15 * time.Second
	declaredCliTimeout = 4 * time.Second
)

var routeRE = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]{0,127})/([A-Za-z0-9][A-Za-z0-9._:-]{0,127})$`)

type ProviderGroup struct {
	Name   string
	Models map[string]string
}

type GroupedProviders map[string]*ProviderGroup

func groupRoutes(routes []string, names map[string]string) GroupedProviders {
	grouped := GroupedProviders{}
	scanned := 0
	for _, route := range routes {
		scanned++
		if scanned > maxLinesScanned {
			break
		}
		match := routeRE.FindStringSubmatch(route)
		if match == nil {
			continue
		}
		providerID, modelID := match[1], match[2]
		group := grouped[providerID]
		if group == nil {
			if len(grouped) >= maxProviders {
				continue
			}
			group = &ProviderGroup{Name: providerID, Models: map[string]string{}}
			grouped[providerID] = group
		}
		if _, exists := group.Models[modelID]; !exists && len(group.Models) < maxModelsPerProv {
			name := modelID
			if custom, ok := names[route]; ok {
				name = custom
			}
			group.Models[modelID] = name
		}
	}
	return grouped
}

func finalizeCatalog(grouped GroupedProviders, defaultModel string) Catalog {
	providers := make([]Provider, 0, len(grouped))
	for id, group := range grouped {
		if len(group.Models) == 0 {
			continue
		}
		models := make([]Model, 0, len(group.Models))
		for modelID, name := range group.Models {
			models = append(models, Model{ID: modelID, Name: name})
		}
		sort.SliceStable(models, func(i, j int) bool { return models[i].ID < models[j].ID })
		providers = append(providers, Provider{ID: id, Name: group.Name, Models: models})
	}
	sort.SliceStable(providers, func(i, j int) bool { return providers[i].ID < providers[j].ID })

	wanted := ""
	if defaultModel != "" && routeRE.MatchString(defaultModel) {
		wanted = defaultModel
	}
	inCatalog := false
	if wanted != "" {
		parts := strings.SplitN(wanted, "/", 2)
		for _, provider := range providers {
			if provider.ID != parts[0] {
				continue
			}
			for _, model := range provider.Models {
				if model.ID == parts[1] {
					inCatalog = true
					break
				}
			}
			if inCatalog {
				break
			}
		}
	}
	if len(providers) == 0 && !inCatalog {
		return EmptyCatalog()
	}
	var resolved *string
	if inCatalog {
		value := wanted
		resolved = &value
	}
	return Catalog{DefaultModel: resolved, Providers: providers}
}

func CatalogFromRoutes(routes []string, defaultModel string, names map[string]string) Catalog {
	return finalizeCatalog(groupRoutes(routes, names), defaultModel)
}

func mergeEndpointModels(grouped GroupedProviders, providerID, providerName string, modelIDs []string) int {
	group := grouped[providerID]
	if group == nil {
		name := providerName
		if name == "" {
			name = providerID
		}
		group = &ProviderGroup{Name: name, Models: map[string]string{}}
	}
	if providerName != "" {
		group.Name = providerName
	}
	added := 0
	for _, modelID := range modelIDs {
		if len(group.Models) >= maxModelsPerProv {
			break
		}
		if _, exists := group.Models[modelID]; exists {
			continue
		}
		if !routeRE.MatchString(providerID + "/" + modelID) {
			continue
		}
		group.Models[modelID] = modelID
		added++
	}
	grouped[providerID] = group
	return added
}

func mergeCatalogGroups(grouped GroupedProviders, catalog Catalog) {
	for _, provider := range catalog.Providers {
		existing := grouped[provider.ID]
		if existing == nil {
			group := &ProviderGroup{Name: provider.Name, Models: map[string]string{}}
			for _, model := range provider.Models {
				if len(group.Models) < maxModelsPerProv {
					group.Models[model.ID] = model.Name
				}
			}
			grouped[provider.ID] = group
			continue
		}
		for _, model := range provider.Models {
			if len(existing.Models) >= maxModelsPerProv {
				break
			}
			if _, exists := existing.Models[model.ID]; !exists {
				existing.Models[model.ID] = model.Name
			}
		}
	}
}

func cleanLines(text string) []string {
	lines := strings.Split(strings.ReplaceAll(agentstream.StripAnsiCodes(text), "\r\n", "\n"), "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(strings.TrimSuffix(lines[i], "\r"))
	}
	if len(lines) > maxLinesScanned {
		lines = lines[:maxLinesScanned]
	}
	return lines
}

// ParseModelListText handles opencode/deveco/codearts route-per-line and
// openclaw text table output.
func ParseModelListText(stdout string) Catalog {
	routes := []string{}
	defaultModel := ""
	labelRE := regexp.MustCompile(`(?i)^(?:default|默认模型|节点默认)\s*[:：]\s*(\S+)`)
	splitRE := regexp.MustCompile(`[\s,|]+`)
	defaultTagRE := regexp.MustCompile(`(^|[\s|])default([\s|]|$)`)
	for _, line := range cleanLines(stdout) {
		if line == "" {
			continue
		}
		if match := labelRE.FindStringSubmatch(line); match != nil {
			candidate := strings.TrimRight(match[1], ".,;")
			if routeRE.MatchString(candidate) {
				defaultModel = candidate
				routes = append(routes, candidate)
			}
			continue
		}
		lineRoute := ""
		for _, token := range splitRE.Split(line, -1) {
			if !routeRE.MatchString(token) {
				continue
			}
			if token == strings.ToUpper(token) && token != strings.ToLower(token) {
				continue
			}
			routes = append(routes, token)
			lineRoute = token
		}
		if lineRoute != "" && defaultTagRE.MatchString(line) {
			defaultModel = lineRoute
		}
	}
	return CatalogFromRoutes(routes, defaultModel, nil)
}

func ParseOpenclawModelListJSON(stdout string) *Catalog {
	start := strings.Index(stdout, "{")
	if start < 0 {
		return nil
	}
	var parsed struct {
		Models []struct {
			Key  string   `json:"key"`
			Name string   `json:"name"`
			Tags []string `json:"tags"`
		} `json:"models"`
	}
	if json.Unmarshal([]byte(stdout[start:]), &parsed) != nil || parsed.Models == nil {
		return nil
	}
	routes := []string{}
	names := map[string]string{}
	defaultModel := ""
	for _, entry := range parsed.Models {
		if !routeRE.MatchString(entry.Key) {
			continue
		}
		routes = append(routes, entry.Key)
		if len(entry.Name) > 0 && len(entry.Name) <= 500 {
			names[entry.Key] = entry.Name
		}
		for _, tag := range entry.Tags {
			if tag == "default" {
				defaultModel = entry.Key
			}
		}
	}
	catalog := CatalogFromRoutes(routes, defaultModel, names)
	return &catalog
}

// ParseDshModelListJsonl parses v1 models JSONL frames.
func ParseDshModelListJsonl(stdout string) Catalog {
	routes := []string{}
	names := map[string]string{}
	providerNames := map[string]string{}
	defaultModel := ""
	for _, line := range cleanLines(stdout) {
		if line == "" {
			continue
		}
		var frame struct {
			V      int                      `json:"v"`
			Type   string                   `json:"type"`
			Models []map[string]interface{} `json:"models"`
		}
		if json.Unmarshal([]byte(line), &frame) != nil {
			continue
		}
		if frame.V != 1 || frame.Type != "models" || frame.Models == nil {
			continue
		}
		for _, entry := range frame.Models {
			route, _ := entry["id"].(string)
			route = strings.TrimSpace(route)
			if !routeRE.MatchString(route) {
				continue
			}
			seen := false
			for _, existing := range routes {
				if existing == route {
					seen = true
					break
				}
			}
			if !seen {
				routes = append(routes, route)
			}
			if _, ok := names[route]; !ok {
				label := ""
				if value, ok := entry["label"].(string); ok && strings.TrimSpace(value) != "" {
					label = strings.TrimSpace(value)
					if len(label) > 500 {
						label = label[:500]
					}
				} else {
					label = strings.SplitN(route, "/", 2)[1]
				}
				names[route] = label
			}
			if display, ok := entry["provider"].(string); ok {
				display = strings.TrimSpace(display)
				providerID := strings.SplitN(route, "/", 2)[0]
				if display != "" && len(display) <= 500 {
					if _, exists := providerNames[providerID]; !exists {
						providerNames[providerID] = display
					}
				}
			}
			if isDefault, _ := entry["default"].(bool); isDefault && defaultModel == "" {
				defaultModel = route
			}
		}
	}
	catalog := CatalogFromRoutes(routes, defaultModel, names)
	for i := range catalog.Providers {
		if name, ok := providerNames[catalog.Providers[i].ID]; ok {
			catalog.Providers[i].Name = name
		}
	}
	return catalog
}

func DshModelsFrameComplete(partialStdout string) bool {
	for _, line := range strings.Split(strings.ReplaceAll(partialStdout, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var frame struct {
			V      int                      `json:"v"`
			Type   string                   `json:"type"`
			Models []map[string]interface{} `json:"models"`
		}
		if json.Unmarshal([]byte(line), &frame) == nil && frame.V == 1 && frame.Type == "models" && len(frame.Models) > 0 {
			return true
		}
	}
	return false
}

func GrokRouteFromCliModelID(cliID string) (string, bool) {
	raw := strings.TrimSpace(cliID)
	if raw == "" {
		return "", false
	}
	if idx := strings.Index(raw, "-"); idx > 0 && idx < len(raw)-1 {
		route := raw[:idx] + "/" + raw[idx+1:]
		if routeRE.MatchString(route) {
			return route, true
		}
	}
	return "", false
}

func ParseGrokModelsList(stdout string) Catalog {
	routes := []string{}
	names := map[string]string{}
	defaultModel := ""
	for _, line := range cleanLines(stdout) {
		if line == "" {
			continue
		}
		if match := regexp.MustCompile(`(?i)^default model\s*:\s*(\S+)`).FindStringSubmatch(line); match != nil {
			if route, ok := GrokRouteFromCliModelID(match[1]); ok {
				found := false
				for _, existing := range routes {
					if existing == route {
						found = true
					}
				}
				if !found {
					routes = append(routes, route)
				}
				defaultModel = route
				names[route] = match[1]
			}
			continue
		}
		match := regexp.MustCompile(`^[-*]\s+(\S+)`).FindStringSubmatch(line)
		if match == nil {
			continue
		}
		route, ok := GrokRouteFromCliModelID(match[1])
		if !ok {
			continue
		}
		found := false
		for _, existing := range routes {
			if existing == route {
				found = true
			}
		}
		if !found {
			routes = append(routes, route)
		}
		names[route] = match[1]
		if strings.HasPrefix(line, "*") && regexp.MustCompile(`(?i)\(default\)`).MatchString(line) && defaultModel == "" {
			defaultModel = route
		}
	}
	return CatalogFromRoutes(routes, defaultModel, names)
}

func ParseKimiProviderListJSON(stdout string) *Catalog {
	start := strings.Index(stdout, "{")
	if start < 0 {
		return nil
	}
	var parsed map[string]interface{}
	if json.Unmarshal([]byte(stdout[start:]), &parsed) != nil {
		return nil
	}
	modelsRaw, ok := parsed["models"].(map[string]interface{})
	if !ok {
		return nil
	}
	routes := []string{}
	names := map[string]string{}
	for rawKey, value := range modelsRaw {
		key := strings.TrimSpace(rawKey)
		route := ""
		if routeRE.MatchString(key) {
			route = key
		} else if entry, ok := value.(map[string]interface{}); ok {
			provider, _ := entry["provider"].(string)
			model, _ := entry["model"].(string)
			candidate := strings.TrimSpace(provider) + "/" + strings.TrimSpace(model)
			if routeRE.MatchString(candidate) {
				route = candidate
			}
		}
		if route == "" {
			continue
		}
		duplicate := false
		for _, existing := range routes {
			if existing == route {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		routes = append(routes, route)
		fallback := strings.SplitN(route, "/", 2)[1]
		if entry, ok := value.(map[string]interface{}); ok {
			if display, ok := entry["displayName"].(string); ok && strings.TrimSpace(display) != "" {
				display = strings.TrimSpace(display)
				if len(display) > 500 {
					display = display[:500]
				}
				names[route] = display
				continue
			}
		}
		names[route] = fallback
	}
	if len(routes) == 0 {
		return nil
	}
	catalog := CatalogFromRoutes(routes, "", names)
	return &catalog
}

func ParseAgyModelsList(stdout string) Catalog {
	routes := []string{}
	names := map[string]string{}
	for _, line := range cleanLines(stdout) {
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		id := strings.TrimSpace(parts[0])
		if id == "" {
			continue
		}
		route := "agy/" + id
		if !routeRE.MatchString(route) {
			continue
		}
		found := false
		for _, existing := range routes {
			if existing == route {
				found = true
				break
			}
		}
		if found {
			continue
		}
		routes = append(routes, route)
		if len(parts) > 1 && strings.TrimSpace(parts[1]) != "" {
			label := strings.TrimSpace(parts[1])
			if len(label) > 500 {
				label = label[:500]
			}
			names[route] = label
		}
	}
	return CatalogFromRoutes(routes, "", names)
}

func ParsePiModelsList(stdout string) Catalog {
	routes := []string{}
	warnRE := regexp.MustCompile(`(?i)^warning\b`)
	noMatchRE := regexp.MustCompile(`(?i)no models match`)
	providerHeaderRE := regexp.MustCompile(`(?i)^provider$`)
	spaceRE := regexp.MustCompile(`\s+`)
	for _, line := range cleanLines(stdout) {
		if line == "" || warnRE.MatchString(line) || noMatchRE.MatchString(line) {
			continue
		}
		fields := spaceRE.Split(line, -1)
		first := fields[0]
		if providerHeaderRE.MatchString(first) {
			continue
		}
		route := ""
		if strings.Contains(first, ":") || strings.Contains(first, "/") {
			route = strings.Replace(first, ":", "/", 1)
		} else if len(fields) >= 2 {
			route = first + "/" + fields[1]
		} else {
			continue
		}
		if !routeRE.MatchString(route) {
			continue
		}
		found := false
		for _, existing := range routes {
			if existing == route {
				found = true
				break
			}
		}
		if !found {
			routes = append(routes, route)
		}
	}
	return CatalogFromRoutes(routes, "", nil)
}

func ParseCursorModelsList(stdout string) Catalog {
	routes := []string{}
	names := map[string]string{}
	defaultModel := ""
	whiteRE := regexp.MustCompile(`\s`)
	defaultRE := regexp.MustCompile(`(?i)\bdefault\b`)
	for _, line := range cleanLines(stdout) {
		sep := strings.Index(line, " - ")
		if sep <= 0 {
			continue
		}
		id := strings.TrimSpace(line[:sep])
		label := strings.TrimSpace(line[sep+3:])
		if id == "" || whiteRE.MatchString(id) {
			continue
		}
		route := "cursor/" + id
		if !routeRE.MatchString(route) {
			continue
		}
		found := false
		for _, existing := range routes {
			if existing == route {
				found = true
				break
			}
		}
		if found {
			continue
		}
		routes = append(routes, route)
		if label != "" {
			if len(label) > 500 {
				label = label[:500]
			}
			names[route] = label
		}
		if defaultModel == "" && defaultRE.MatchString(label) {
			defaultModel = route
		}
	}
	return CatalogFromRoutes(routes, defaultModel, names)
}

func ParseOmpModelsJSON(stdout string) *Catalog {
	var parsed struct {
		Models []map[string]interface{} `json:"models"`
	}
	if json.Unmarshal([]byte(stdout), &parsed) != nil || parsed.Models == nil {
		return nil
	}
	routes := []string{}
	names := map[string]string{}
	seen := map[string]bool{}
	for _, entry := range parsed.Models {
		bare, _ := entry["id"].(string)
		bare = strings.TrimSpace(bare)
		if bare == "" {
			continue
		}
		provider, _ := entry["provider"].(string)
		selector, _ := entry["selector"].(string)
		route := strings.TrimSpace(selector)
		if route == "" {
			if provider = strings.TrimSpace(provider); provider != "" {
				route = provider + "/" + bare
			} else {
				route = bare
			}
		}
		if len(routes) >= maxLinesScanned || seen[route] || !routeRE.MatchString(route) {
			continue
		}
		seen[route] = true
		routes = append(routes, route)
		if label, _ := entry["name"].(string); strings.TrimSpace(label) != "" {
			label = strings.TrimSpace(label)
			if len(label) > 500 {
				label = label[:500]
			}
			names[route] = label
		}
	}
	catalog := CatalogFromRoutes(routes, "", names)
	return &catalog
}

func ParseZeroclawModelsList(stdout string) Catalog {
	routes := []string{}
	seen := map[string]bool{}
	provider := ""
	headerRE := regexp.MustCompile(`^\[([A-Za-z0-9][A-Za-z0-9._-]{0,127})\]$`)
	modelRE := regexp.MustCompile(`(?i)^models?\s*[:：]\s*(\S+)`)
	for _, line := range cleanLines(stdout) {
		if match := headerRE.FindStringSubmatch(line); match != nil {
			provider = match[1]
			continue
		}
		match := modelRE.FindStringSubmatch(line)
		if match == nil || provider == "" {
			continue
		}
		id := strings.TrimRight(match[1], ".,;")
		route := provider + "/" + id
		if !routeRE.MatchString(route) || seen[route] {
			continue
		}
		seen[route] = true
		routes = append(routes, route)
	}
	return CatalogFromRoutes(routes, "", nil)
}

func ParseQwenpawModelsList(stdout string) Catalog {
	routes := []string{}
	names := map[string]string{}
	seen := map[string]bool{}
	provider := ""
	defaultModel := ""
	inActiveSlot := false
	modelRE := regexp.MustCompile(`^-\s+(.+?)\s+\(([A-Za-z0-9][A-Za-z0-9._:-]*)\)(?:\s+\[[^\]]*\])?$`)
	headerRE := regexp.MustCompile(`^([^\s(][^(]*?)\s+\(([A-Za-z0-9][A-Za-z0-9._-]*)\)(?:\s+\[[^\]]*\])?$`)
	activeHeaderRE := regexp.MustCompile(`(?i)^active model slot`)
	activeRE := regexp.MustCompile(`(?i)^LLM\s*:\s*([A-Za-z0-9][\w.-]*)\s*/\s*([A-Za-z0-9][\w.:-]*)`)
	for _, line := range cleanLines(stdout) {
		if match := modelRE.FindStringSubmatch(line); match != nil && provider != "" {
			route := provider + "/" + match[2]
			if !routeRE.MatchString(route) || seen[route] {
				continue
			}
			seen[route] = true
			routes = append(routes, route)
			label := strings.TrimSpace(match[1])
			if label != "" {
				if len(label) > 500 {
					label = label[:500]
				}
				names[route] = label
			}
			continue
		}
		if match := headerRE.FindStringSubmatch(line); match != nil && !strings.HasPrefix(line, "-") {
			provider = match[2]
			inActiveSlot = false
			continue
		}
		if activeHeaderRE.MatchString(line) {
			inActiveSlot = true
			provider = ""
			continue
		}
		if match := activeRE.FindStringSubmatch(line); match != nil && inActiveSlot {
			route := match[1] + "/" + match[2]
			if routeRE.MatchString(route) {
				defaultModel = route
			}
		}
	}
	if defaultModel != "" && !seen[defaultModel] && routeRE.MatchString(defaultModel) {
		routes = append(routes, defaultModel)
	}
	return CatalogFromRoutes(routes, defaultModel, names)
}

func ParseModelCatalogOutput(agentName, stdout string) Catalog {
	switch agentName {
	case "omp":
		if catalog := ParseOmpModelsJSON(stdout); catalog != nil {
			return *catalog
		}
		return EmptyCatalog()
	case "zeroclaw":
		return ParseZeroclawModelsList(stdout)
	case "qwenpaw":
		return ParseQwenpawModelsList(stdout)
	case "openclaw":
		if catalog := ParseOpenclawModelListJSON(stdout); catalog != nil && len(catalog.Providers) > 0 {
			return *catalog
		}
	case "cursor-agent":
		return ParseCursorModelsList(stdout)
	case "dsh":
		return ParseDshModelListJsonl(stdout)
	case "agy":
		return ParseAgyModelsList(stdout)
	case "pi":
		return ParsePiModelsList(stdout)
	case "grok":
		return ParseGrokModelsList(stdout)
	case "kimi":
		if catalog := ParseKimiProviderListJSON(stdout); catalog != nil {
			return *catalog
		}
		return EmptyCatalog()
	}
	return ParseModelListText(stdout)
}

type ModelListSpec struct {
	Argv           []string
	FallbackArgv   []string
	Timeout        time.Duration
	MaxOutputBytes int
	StopWhen       func(partial string) bool
}

var agentModelList = map[string]ModelListSpec{
	"opencode":     {Argv: []string{"models"}, Timeout: 30 * time.Second, MaxOutputBytes: 256 * 1024},
	"openclaw":     {Argv: []string{"models", "list", "--json"}, Timeout: 60 * time.Second, MaxOutputBytes: 1024 * 1024},
	"codearts":     {Argv: []string{"models", "--verbose"}, FallbackArgv: []string{"models"}, Timeout: 20 * time.Second, MaxOutputBytes: 512 * 1024},
	"deveco":       {Argv: []string{"models"}, Timeout: 20 * time.Second, MaxOutputBytes: 256 * 1024},
	"omp":          {Argv: []string{"models", "--json"}, Timeout: 15 * time.Second, MaxOutputBytes: 256 * 1024},
	"zeroclaw":     {Argv: []string{"models", "list"}, Timeout: 15 * time.Second, MaxOutputBytes: 256 * 1024},
	"qwenpaw":      {Argv: []string{"models", "list"}, Timeout: 25 * time.Second, MaxOutputBytes: 512 * 1024},
	"cursor-agent": {Argv: []string{"--list-models"}, Timeout: 20 * time.Second, MaxOutputBytes: 256 * 1024},
	"dsh":          {Argv: []string{"--profile", "multica", "--list-models"}, Timeout: 10 * time.Second, MaxOutputBytes: 256 * 1024, StopWhen: DshModelsFrameComplete},
	"agy":          {Argv: []string{"models"}, Timeout: 10 * time.Second, MaxOutputBytes: 256 * 1024},
	"pi":           {Argv: []string{"--list-models"}, Timeout: 15 * time.Second, MaxOutputBytes: 256 * 1024},
	"grok":         {Argv: []string{"models"}, Timeout: 15 * time.Second, MaxOutputBytes: 256 * 1024},
	"kimi":         {Argv: []string{"provider", "list", "--json"}, Timeout: 15 * time.Second, MaxOutputBytes: 512 * 1024},
}

// Agent capabilities map: only agents whose catalogs are implemented here.
var knownCapabilities = map[string]string{
	"claude": "control", "codex": "config", "opencode": "cli", "codebuddy": "config",
	"codearts": "cli", "deveco": "cli", "openclaw": "cli", "hermes": "acp",
	"pi": "cli", "omp": "cli", "cursor-agent": "cli", "kimi": "cli",
	"reasonix": "acp", "dsh": "cli", "kiro-cli": "acp", "agy": "cli",
	"qodercli": "acp", "qoderclicn": "acp", "traecli": "acp", "grok": "cli",
	"qwen": "config", "qwenpaw": "cli", "mcode": "config", "zeroclaw": "cli",
	"dim": "acp",
}

func staticCatalogFor(agentName string) *Catalog {
	if agentName != "claude" {
		return nil
	}
	entries := [][2]string{
		{"claude-opus-5-5", "Claude Opus 5.5"},
		{"claude-sonnet-5", "Claude Sonnet 5"},
		{"claude-sonnet-4-6", "Claude Sonnet 4.6"},
		{"claude-fable-5-1", "Claude Fable 5.1"},
		{"claude-fable-5", "Claude Fable 5"},
		{"claude-opus-5", "Claude Opus 5"},
		{"claude-opus-4-8", "Claude Opus 4.8"},
		{"claude-opus-4-7", "Claude Opus 4.7"},
		{"claude-haiku-4-5-20251001", "Claude Haiku 4.5"},
		{"claude-opus-4-6", "Claude Opus 4.6"},
		{"claude-sonnet-4-5", "Claude Sonnet 4.5"},
	}
	models := make([]Model, 0, len(entries))
	for _, entry := range entries {
		models = append(models, Model{ID: entry[0], Name: entry[1]})
	}
	defaultModel := "anthropic/claude-sonnet-4-6"
	return &Catalog{
		DefaultModel: &defaultModel,
		Providers:    []Provider{{ID: "anthropic", Name: "Anthropic", Models: models}},
	}
}

type Options struct {
	AgentName             string
	ExecPath              string
	Cwd                   string
	Logger                func(message string)
	ReadAgentDefaultModel func() string
	TTL                   time.Duration
	RunCommand            func(ctx context.Context, opts agentrun.RunAgentCommandOptions) (string, error)
}

type Loader struct {
	opts     Options
	mu       sync.Mutex
	cached   *Catalog
	cachedAt time.Time
}

func NewLoader(opts Options) *Loader {
	if opts.TTL <= 0 {
		opts.TTL = defaultCacheTTL
	}
	return &Loader{opts: opts}
}

func (l *Loader) logger(message string) {
	if l.opts.Logger != nil {
		l.opts.Logger(message)
	}
}

func (l *Loader) isFresh(catalog *Catalog, now time.Time) bool {
	if l.cached == nil {
		return false
	}
	ttl := l.opts.TTL
	if len(catalog.Providers) == 0 && catalog.DefaultModel == nil {
		ttl = emptyCatalogTTL
	}
	return now.Sub(l.cachedAt) < ttl
}

func (l *Loader) Load(ctx context.Context, force bool) Catalog {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if !force && l.cached != nil && l.isFresh(l.cached, now) {
		return *l.cached
	}
	catalog := l.resolve(ctx)
	l.cached = &catalog
	l.cachedAt = now
	return catalog
}

func (l *Loader) resolve(ctx context.Context) Catalog {
	agentName := l.opts.AgentName
	capability, known := knownCapabilities[agentName]
	if !known || capability == "none" {
		return EmptyCatalog()
	}
	grouped := GroupedProviders{}
	defaultModel := ""
	if l.opts.ReadAgentDefaultModel != nil {
		defaultModel = strings.TrimSpace(l.opts.ReadAgentDefaultModel())
	}
	liveClaude := false
	if agentName == "claude" && l.opts.ExecPath != "" {
		if live := discoverClaudeCatalog(ctx, l.opts.ExecPath, l.opts.Logger); live != nil {
			mergeCatalogGroups(grouped, *live)
			if defaultModel == "" && live.DefaultModel != nil {
				defaultModel = *live.DefaultModel
			}
			liveClaude = true
			l.logger(fmt.Sprintf("model catalog: claude live discovery -> %d model(s)", len(live.Providers[0].Models)))
		}
	}
	if static := staticCatalogFor(agentName); static != nil && capability != "config" && !liveClaude {
		mergeCatalogGroups(grouped, *static)
		if defaultModel == "" && static.DefaultModel != nil {
			defaultModel = *static.DefaultModel
		}
	}
	if spec, ok := agentModelList[agentName]; ok {
		runner := l.opts.RunCommand
		if runner == nil {
			runner = agentrun.RunAgentCommand
		}
		runSpec := func(argv []string, label string) Catalog {
			env := []string(nil)
			if agentName == "codearts" {
				env = codeartsDiscoveryEnv()
			}
			stdout, err := runner(ctx, agentrun.RunAgentCommandOptions{
				ExecPath: l.opts.ExecPath, Argv: argv, Timeout: spec.Timeout,
				MaxOutputBytes: spec.MaxOutputBytes, Cwd: l.opts.Cwd,
				Env: env, StopWhen: spec.StopWhen,
			})
			if err != nil {
				l.logger("model catalog: " + agentName + " " + label + " failed: " + err.Error())
				return EmptyCatalog()
			}
			return ParseModelCatalogOutput(agentName, stdout)
		}
		label := strings.Join(spec.Argv, " ")
		fromCLI := runSpec(spec.Argv, label)
		if len(fromCLI.Providers) == 0 && len(spec.FallbackArgv) > 0 {
			fromCLI = runSpec(spec.FallbackArgv, strings.Join(spec.FallbackArgv, " "))
		}
		if len(fromCLI.Providers) > 0 {
			mergeCatalogGroups(grouped, fromCLI)
			if defaultModel == "" && fromCLI.DefaultModel != nil {
				defaultModel = *fromCLI.DefaultModel
			}
			l.logger(fmt.Sprintf("model catalog: %s %s -> %d provider(s)", agentName, label, len(fromCLI.Providers)))
		}
	} else if capability == "cli" {
		// known agent without a device CLI listing spec: keep static only.
	}
	if agentName == "hermes" {
		config := readHermesConfig()
		if config.defaultModel != "" && defaultModel == "" {
			defaultModel = config.defaultModel
		}
		client := &http.Client{Timeout: 8 * time.Second}
		for _, endpoint := range config.endpoints {
			ids := probeProviderModels(ctx, client, endpoint.baseURL, endpoint.apiKey, 8*time.Second)
			if ids == nil {
				l.logger(fmt.Sprintf("model catalog: %s provider %s unreachable at %s; keeping the CLI list", agentName, endpoint.id, endpoint.baseURL))
				continue
			}
			added := mergeEndpointModels(grouped, endpoint.id, endpoint.name, ids)
			l.logger(fmt.Sprintf("model catalog: %s provider %s +%d model(s) from %s", agentName, endpoint.id, added, endpoint.baseURL))
		}
	}
	return finalizeCatalog(grouped, defaultModel)
}

type providerEndpoint struct {
	id      string
	name    string
	baseURL string
	apiKey  string
}

type providerConfig struct {
	endpoints    []providerEndpoint
	defaultModel string
}

var nonChatModelRE = regexp.MustCompile(`(?i)(embed|rerank|bge|whisper|\btts\b|\basr\b|moderation|dall-e|stable-diffusion|inpaint|-vl\b|\bvl-|vl-chat|vision-only)`)

func parseModelIDs(body []byte) []string {
	var value interface{}
	if json.Unmarshal(body, &value) != nil {
		return nil
	}
	ids := make([]string, 0)
	pushEntry := func(entry interface{}) {
		if len(ids) >= maxModelsPerProv {
			return
		}
		add := func(id string) {
			id = strings.TrimSpace(id)
			if id != "" && !nonChatModelRE.MatchString(id) && len(ids) < maxModelsPerProv {
				ids = append(ids, id)
			}
		}
		if text, ok := entry.(string); ok {
			add(text)
			return
		}
		record, ok := entry.(map[string]interface{})
		if !ok {
			return
		}
		for _, key := range []string{"id", "key", "model"} {
			if text, ok := record[key].(string); ok && strings.TrimSpace(text) != "" {
				add(text)
				return
			}
		}
	}
	if list, ok := value.([]interface{}); ok {
		for _, entry := range list {
			pushEntry(entry)
		}
		return ids
	}
	record, ok := value.(map[string]interface{})
	if !ok {
		return nil
	}
	list, ok := record["data"].([]interface{})
	if !ok {
		list, ok = record["models"].([]interface{})
	}
	if !ok {
		return nil
	}
	for _, entry := range list {
		pushEntry(entry)
	}
	return ids
}

func probeProviderModels(ctx context.Context, client *http.Client, baseURL, apiKey string, timeout time.Duration) []string {
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	url := strings.TrimRight(baseURL, "/") + "/models"
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, url, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Accept", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil
	}
	return parseModelIDs(body)
}

func unquoteYAML(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if len(value) >= 2 {
		first, last := value[0], value[len(value)-1]
		if (first == '"' && last == '"') || (first == '\'' && last == '\'') {
			return strings.TrimSpace(value[1 : len(value)-1])
		}
	}
	return value
}

func readHermesConfig() providerConfig {
	home, _ := os.UserHomeDir()
	candidates := make([]string, 0, 6)
	if cfg := os.Getenv("HERMES_CONFIG"); cfg != "" {
		candidates = append(candidates, cfg)
	}
	if hermesHome := os.Getenv("HERMES_HOME"); hermesHome != "" {
		candidates = append(candidates, filepath.Join(hermesHome, "config.yaml"))
	}
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		candidates = append(candidates, filepath.Join(local, "hermes", "config.yaml"))
	}
	candidates = append(candidates,
		filepath.Join(home, ".hermes", "config.yaml"),
		filepath.Join(home, ".config", "hermes", "config.yaml"),
	)
	var text string
	found := false
	for _, path := range candidates {
		if data, err := os.ReadFile(path); err == nil {
			text = string(data)
			found = true
			break
		}
	}
	if !found {
		return providerConfig{}
	}
	return parseHermesConfig(text)
}

func parseHermesConfig(text string) providerConfig {
	endpoints := make([]providerEndpoint, 0)
	var current providerEndpoint
	flush := func() {
		if current.id != "" && current.baseURL != "" {
			endpoints = append(endpoints, current)
		}
		current = providerEndpoint{}
	}
	provider := ""
	model := ""
	section := ""
	sectionIndent := -1
	keyRE := regexp.MustCompile(`^([A-Za-z0-9_.-]+)\s*:\s*(.*)$`)
	for _, rawLine := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		indent := len(rawLine) - len(strings.TrimLeft(rawLine, " \t"))
		if section != "" && indent <= sectionIndent {
			flush()
			section = ""
		}
		if section == "" {
			if regexp.MustCompile(`^custom_providers\s*:`).MatchString(line) {
				section = "custom_providers"
				sectionIndent = indent
			} else if regexp.MustCompile(`^model\s*:`).MatchString(line) {
				section = "model"
				sectionIndent = indent
			}
			continue
		}
		if section == "custom_providers" {
			if strings.HasPrefix(line, "-") {
				flush()
				item := strings.TrimSpace(strings.TrimPrefix(line, "-"))
				if match := keyRE.FindStringSubmatch(item); match != nil {
					applyHermesEntry(&current, match[1], match[2])
				}
				continue
			}
			if match := keyRE.FindStringSubmatch(line); match != nil {
				applyHermesEntry(&current, match[1], match[2])
			}
			continue
		}
		if match := keyRE.FindStringSubmatch(line); match != nil {
			value := unquoteYAML(match[2])
			if match[1] == "provider" {
				provider = value
			} else if match[1] == "default" {
				model = value
			}
		}
	}
	flush()
	defaultModel := ""
	if provider != "" && model != "" {
		defaultModel = provider + "/" + model
	}
	return providerConfig{endpoints: endpoints, defaultModel: defaultModel}
}

func applyHermesEntry(target *providerEndpoint, key, rawValue string) {
	value := unquoteYAML(rawValue)
	if value == "" {
		return
	}
	switch key {
	case "name":
		target.id = value
		target.name = value
	case "base_url", "baseUrl":
		target.baseURL = value
	case "api_key", "apiKey":
		target.apiKey = value
	}
}

func codeartsDiscoveryEnv() []string {
	home, _ := os.UserHomeDir()
	configDir := filepath.Join(home, ".codeartsdoer")
	env := append([]string(nil), os.Environ()...)
	overrides := map[string]string{
		"package_tag": "undefined", "CODEAGENT_USE_MESSAGE_FEEDBACK": "false",
		"OMO_SEND_ANONYMOUS_TELEMETRY": "0", "SCENARIO": "codeartsdoer",
		"OPENCODE_CHANNEL": "latest", "OPENCODE_CONFIG_FILE": "codearts_cli.json,codearts_cli.jsonc",
		"OPENCODE_MODE": "tui", "PLUGIN_ENV": "hc", "OPENCODE_DISABLE_MODELS_FETCH": "1",
		"OPENCODE_DISABLE_AUTOUPDATE": "true", "OPENCODE_ALWAYS_NOTIFY_UPDATE": "false",
		"KERNEL_DATA_DIR": filepath.Join(configDir, "cli-data"), "KERNEL_CONFIG_DIR": configDir,
		"OPENCODE_CONFIG": filepath.Join(configDir, "codearts_cli.json"),
	}
	keys := make([]string, 0, len(overrides))
	for key := range overrides {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		env = append(env, key+"="+overrides[key])
	}
	return env
}
