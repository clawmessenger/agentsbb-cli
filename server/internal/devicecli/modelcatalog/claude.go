package modelcatalog

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agentrun"
)

var claudeListModelsArgs = []string{
	"--print", "--verbose", "--input-format", "stream-json",
	"--output-format", "stream-json", "--strict-mcp-config",
}

const (
	claudeListModelsRequestID = "agentsbb-list-models"
	claudeCatalogProvider     = "anthropic"
	claudeListModelsTimeout   = 20 * time.Second
)

type claudeModelRow struct {
	Value         string
	ResolvedModel string
	DisplayName   string
	Disabled      bool
}

// parseClaudeListModels extracts the list_models control response rows.
func parseClaudeListModels(stdout string) (rows []claudeModelRow, unsupported bool, found bool) {
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var envelope map[string]interface{}
		if json.Unmarshal([]byte(line), &envelope) != nil {
			continue
		}
		if envelope["type"] != "control_response" {
			continue
		}
		response, ok := envelope["response"].(map[string]interface{})
		if !ok {
			continue
		}
		if response["request_id"] != claudeListModelsRequestID {
			continue
		}
		if subtype, _ := response["subtype"].(string); subtype != "success" {
			reason := subtype
			if text, ok := response["error"].(string); ok {
				reason = text
			}
			return nil, strings.Contains(strings.ToLower(reason), "unsupported control request subtype"), true
		}
		payload, ok := response["response"].(map[string]interface{})
		if !ok {
			return nil, false, true
		}
		modelsRaw, ok := payload["models"].([]interface{})
		if !ok {
			return nil, false, true
		}
		for _, item := range modelsRaw {
			record, ok := item.(map[string]interface{})
			if !ok {
				continue
			}
			resolved, _ := record["resolvedModel"].(string)
			resolved = strings.TrimSpace(resolved)
			if resolved == "" {
				continue
			}
			value, _ := record["value"].(string)
			display, _ := record["displayName"].(string)
			display = strings.TrimSpace(display)
			if display == "" {
				display = resolved
			}
			disabled, _ := record["disabled"].(bool)
			rows = append(rows, claudeModelRow{
				Value: strings.TrimSpace(value), ResolvedModel: resolved,
				DisplayName: display, Disabled: disabled,
			})
		}
		return rows, false, true
	}
	return nil, false, false
}

func claudeCatalogFromRows(rows []claudeModelRow) Catalog {
	models := map[string]string{}
	provisional := map[string]bool{}
	defaultModel := ""
	for _, row := range rows {
		if row.Disabled {
			continue
		}
		route := claudeCatalogProvider + "/" + row.ResolvedModel
		if !routeRE.MatchString(route) {
			continue
		}
		if row.ResolvedModel != "" {
			isDefault := row.Value == "default"
			if _, exists := models[row.ResolvedModel]; !exists {
				models[row.ResolvedModel] = row.DisplayName
				if isDefault {
					provisional[row.ResolvedModel] = true
				}
			} else if !isDefault && provisional[row.ResolvedModel] {
				models[row.ResolvedModel] = row.DisplayName
				delete(provisional, row.ResolvedModel)
			}
		}
		if row.Value == "default" && defaultModel == "" {
			defaultModel = route
		}
	}
	if len(models) == 0 {
		return EmptyCatalog()
	}
	ids := make([]string, 0, len(models))
	for id := range models {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	list := make([]Model, 0, len(ids))
	for _, id := range ids {
		list = append(list, Model{ID: id, Name: models[id]})
	}
	catalog := Catalog{Providers: []Provider{{ID: claudeCatalogProvider, Name: claudeCatalogProvider, Models: list}}}
	if defaultModel != "" {
		catalog.DefaultModel = &defaultModel
	}
	return catalog
}

func probeClaudeModels(ctx context.Context, execPath string, logger func(string)) string {
	inv := agentrun.BuildSpawnInvocation(execPath, claudeListModelsArgs)
	probeCtx, cancel := context.WithTimeout(ctx, claudeListModelsTimeout)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, inv.File, inv.Args...)
	if attr := hiddenProcAttr(); attr != nil {
		cmd.SysProcAttr = attr
	}
	request, _ := json.Marshal(map[string]interface{}{
		"type": "control_request", "request_id": claudeListModelsRequestID,
		"request": map[string]string{"subtype": "list_models"},
	})
	cmd.Stdin = bytes.NewReader(append(request, '\n'))
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if stdout.Len() == 0 {
		if err != nil && logger != nil {
			logger("claude model discovery: no output: " + err.Error())
		}
		return ""
	}
	return stdout.String()
}

func discoverClaudeCatalog(ctx context.Context, execPath string, logger func(string)) *Catalog {
	stdout := probeClaudeModels(ctx, execPath, logger)
	if strings.TrimSpace(stdout) == "" {
		return nil
	}
	rows, unsupported, found := parseClaudeListModels(stdout)
	if !found {
		if logger != nil {
			logger("claude model discovery: no list_models reply in output")
		}
		return nil
	}
	if unsupported {
		if logger != nil {
			logger("claude model discovery: CLI does not support list_models; using static catalog")
		}
		return nil
	}
	catalog := claudeCatalogFromRows(rows)
	if len(catalog.Providers) == 0 {
		return nil
	}
	return &catalog
}
