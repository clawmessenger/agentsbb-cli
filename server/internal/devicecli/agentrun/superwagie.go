package agentrun

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/state"
)

// SuperWagie (犇马) has no CLI executable: it is a local GUI app exposing an
// opencode-v2-style HTTP API. A turn creates a session, subscribes to the
// global SSE stream, sends a prompt and collects session.text.delta events
// until session.idle. Mirrors superwagie-turn.ts.

const (
	superWagieDefaultPort   = "57123"
	superWagieReadyTimeout  = 90 * time.Second
	superWagiePollInterval  = 500 * time.Millisecond
	superWagieMaxRespBytes  = 4 << 20
	superWagieAbortErrorMsg = "superwagie turn aborted"
)

type superWagieConfig struct {
	Port     string
	Dir      string
	Token    string
	Exe      string
	AutoPort bool
}

type superWagieFileConfig struct {
	Port  string `json:"port"`
	Dir   string `json:"dir"`
	Token string `json:"token"`
	Exe   string `json:"exe"`
}

// SuperWagie stores its local server port and bearer token in the desktop
// app's settings.json. Reading it here keeps the CLI in sync with both the
// packaged app (whose port can change) and the HMR dev server (3901), without
// requiring a hand-written superwagie.json.
type superWagieSettingsFile struct {
	DesktopLocalPort        json.RawMessage `json:"desktopLocalPort"`
	DesktopLocalClientToken string          `json:"desktopLocalClientToken"`
}

func readSuperWagieSettings() superWagieSettingsFile {
	var out superWagieSettingsFile
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return out
	}
	data, err := os.ReadFile(filepath.Join(home, ".config", "openchamber", "settings.json"))
	if err != nil {
		return out
	}
	_ = json.Unmarshal(data, &out)
	return out
}

func (s superWagieSettingsFile) port() string {
	raw := strings.TrimSpace(string(s.DesktopLocalPort))
	raw = strings.Trim(raw, "\"")
	if raw == "" || raw == "null" {
		return ""
	}
	return raw
}

func superWagieAbortError() error { return errors.New(superWagieAbortErrorMsg) }

func readSuperWagieConfig() superWagieConfig {
	file := superWagieFileConfig{}
	paths := []string{filepath.Join(state.StateHome(), "superwagie.json")}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		paths = append(paths, filepath.Join(home, ".agentsbb", "superwagie.json"))
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var parsed superWagieFileConfig
		if json.Unmarshal(data, &parsed) != nil {
			continue
		}
		file = parsed
		break
	}
	settings := readSuperWagieSettings()
	port := strings.TrimSpace(os.Getenv("SUPERWAGIE_PORT"))
	explicitPort := port != ""
	if port == "" {
		port = strings.TrimSpace(file.Port)
		explicitPort = port != ""
	}
	if port == "" {
		port = settings.port()
	}
	if port == "" {
		port = superWagieDefaultPort
	}
	dir := strings.TrimSpace(os.Getenv("SUPERWAGIE_DIR"))
	if dir == "" {
		dir = strings.TrimSpace(file.Dir)
	}
	token := strings.TrimSpace(os.Getenv("SUPERWAGIE_TOKEN"))
	if token == "" {
		token = strings.TrimSpace(file.Token)
	}
	if token == "" {
		token = strings.TrimSpace(settings.DesktopLocalClientToken)
	}
	exe := strings.TrimSpace(os.Getenv("SUPERWAGIE_EXE"))
	if exe == "" {
		exe = strings.TrimSpace(file.Exe)
	}
	return superWagieConfig{Port: port, Dir: dir, Token: token, Exe: exe, AutoPort: !explicitPort}
}

func superWagieHeaders(token string) map[string]string {
	headers := map[string]string{}
	if token != "" {
		headers["Authorization"] = "Bearer " + token
	}
	return headers
}

func superWagieSleep(ctx context.Context, ms time.Duration) error {
	if ctx.Err() != nil {
		return superWagieAbortError()
	}
	timer := time.NewTimer(ms)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return superWagieAbortError()
	case <-timer.C:
		return nil
	}
}

func superWagieServerAlive(ctx context.Context, client *http.Client, base string, headers map[string]string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/health", nil)
	if err != nil {
		return false
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	return resp.StatusCode < 500
}

func ensureSuperWagieServer(ctx context.Context, client *http.Client, base string, headers map[string]string, cfg superWagieConfig) error {
	if ctx.Err() != nil {
		return superWagieAbortError()
	}
	if superWagieServerAlive(ctx, client, base, headers) {
		return nil
	}
	exe := strings.TrimSpace(cfg.Exe)
	if exe == "" {
		return fmt.Errorf("superwagie server unreachable at %s and no executable configured; set exe in ~/.agentsbb/superwagie.json or SUPERWAGIE_EXE", base)
	}
	if info, err := os.Stat(exe); err != nil || info.IsDir() {
		return fmt.Errorf("superwagie server unreachable at %s and no executable configured; set exe in ~/.agentsbb/superwagie.json or SUPERWAGIE_EXE", base)
	}
	fmt.Fprintf(os.Stderr, "superwagie: starting desktop app at %s\n", exe)
	_ = startSuperWagieDetached(exe)
	deadline := time.Now().Add(superWagieReadyTimeout)
	for time.Now().Before(deadline) {
		if err := superWagieSleep(ctx, superWagiePollInterval); err != nil {
			return err
		}
		if superWagieServerAlive(ctx, client, base, headers) {
			return nil
		}
	}
	return fmt.Errorf("superwagie server did not become ready within %dms", superWagieReadyTimeout.Milliseconds())
}

func superWagieRequest(ctx context.Context, client *http.Client, method, rawURL string, headers map[string]string, body []byte, contentType string) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return 0, nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, superWagieMaxRespBytes))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, data, nil
}

type superWagieStreamEvent struct {
	Type string `json:"type"`
	Data struct {
		SessionID string          `json:"sessionID"`
		Delta     string          `json:"delta"`
		Text      string          `json:"text"`
		Error     json.RawMessage `json:"error"`
	} `json:"data"`
	Properties struct {
		SessionID string          `json:"sessionID"`
		Delta     string          `json:"delta"`
		Text      string          `json:"text"`
		Error     json.RawMessage `json:"error"`
	} `json:"properties"`
}

func superWagieEventErrorText(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return strings.TrimSpace(text)
	}
	var shaped struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &shaped) == nil {
		message := strings.TrimSpace(shaped.Message)
		kind := strings.TrimSpace(shaped.Type)
		if kind != "" && message != "" {
			return kind + ": " + message
		}
		if message != "" {
			return message
		}
		return kind
	}
	return trimmed
}

func superWagieEventSessionID(event superWagieStreamEvent) string {
	if id := strings.TrimSpace(event.Data.SessionID); id != "" {
		return id
	}
	return strings.TrimSpace(event.Properties.SessionID)
}

func superWagieEventDelta(event superWagieStreamEvent) string {
	if event.Data.Delta != "" {
		return event.Data.Delta
	}
	return event.Properties.Delta
}

func superWagieEventText(event superWagieStreamEvent) string {
	if event.Data.Text != "" {
		return event.Data.Text
	}
	return event.Properties.Text
}

func superWagieEventError(event superWagieStreamEvent) string {
	if msg := superWagieEventErrorText(event.Data.Error); msg != "" {
		return msg
	}
	return superWagieEventErrorText(event.Properties.Error)
}

func collectSuperWagieStream(ctx context.Context, body io.Reader, sessionID string, onChunk func(string)) (string, error) {
	fullText := ""
	processLine := func(line string) (idle bool, err error) {
		if !strings.HasPrefix(line, "data:") {
			return false, nil
		}
		payload := strings.TrimSpace(line[5:])
		if payload == "" || payload == "[DONE]" {
			return false, nil
		}
		var event superWagieStreamEvent
		if json.Unmarshal([]byte(payload), &event) != nil {
			return false, nil
		}
		eventSession := superWagieEventSessionID(event)
		if eventSession != "" && eventSession != sessionID {
			return false, nil
		}
		switch event.Type {
		case "session.text.delta":
			if delta := superWagieEventDelta(event); delta != "" {
				fullText += delta
				if onChunk != nil {
					onChunk(delta)
				}
			}
		case "session.text.ended":
			if text := superWagieEventText(event); text != "" {
				fullText = text
			}
		case "session.error", "session.execution.failed":
			msg := superWagieEventError(event)
			if msg == "" {
				msg = event.Type
			}
			return false, fmt.Errorf("superwagie session error: %s", msg)
		case "session.execution.interrupted":
			msg := superWagieEventError(event)
			if msg == "" {
				msg = "interrupted"
			}
			return false, fmt.Errorf("superwagie session error: %s", msg)
		case "session.idle", "session.execution.succeeded":
			return true, nil
		}
		return false, nil
	}
	reader := bufio.NewReader(body)
	for {
		if ctx.Err() != nil {
			return "", superWagieAbortError()
		}
		line, readErr := reader.ReadString('\n')
		if len(line) > 0 {
			line = strings.TrimRight(line, "\r\n")
			idle, err := processLine(line)
			if err != nil {
				return "", err
			}
			if idle {
				return fullText, nil
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			if ctx.Err() != nil {
				return "", superWagieAbortError()
			}
			return "", readErr
		}
	}
	return fullText, nil
}

// RunSuperWagieTurn executes one turn against the local SuperWagie GUI HTTP
// service and returns the final assistant text.
func RunSuperWagieTurn(ctx context.Context, prompt, cwd string, onChunk func(string)) (string, error) {
	if ctx.Err() != nil {
		return "", superWagieAbortError()
	}
	cfg := readSuperWagieConfig()
	headers := superWagieHeaders(cfg.Token)
	client := &http.Client{}
	if cfg.AutoPort {
		probeClient := &http.Client{Timeout: 2 * time.Second}
		seen := map[string]bool{}
		for _, candidate := range []string{cfg.Port, "57123", "60502", "3901"} {
			if candidate == "" || seen[candidate] {
				continue
			}
			seen[candidate] = true
			if superWagieServerAlive(ctx, probeClient, "http://127.0.0.1:"+candidate, headers) {
				cfg.Port = candidate
				break
			}
		}
	}
	base := "http://127.0.0.1:" + cfg.Port
	if err := ensureSuperWagieServer(ctx, client, base, headers, cfg); err != nil {
		return "", err
	}
	directory := strings.TrimSpace(cfg.Dir)
	if directory == "" {
		directory = strings.TrimSpace(cwd)
	}
	createBody := map[string]interface{}{}
	if directory != "" {
		createBody["location"] = map[string]string{"directory": directory}
	}
	encodedCreate, _ := json.Marshal(createBody)
	status, respBody, err := superWagieRequest(ctx, client, http.MethodPost, base+"/api/session", headers, encodedCreate, "application/json")
	if err != nil {
		return "", fmt.Errorf("superwagie create session: %w", err)
	}
	if status < 200 || status >= 300 {
		return "", fmt.Errorf("superwagie create session -> HTTP %d: %s", status, string(respBody))
	}
	var created struct {
		ID   string `json:"id"`
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.Unmarshal(respBody, &created) != nil {
		return "", errors.New("superwagie create session: invalid response")
	}
	sessionID := strings.TrimSpace(created.Data.ID)
	if sessionID == "" {
		sessionID = strings.TrimSpace(created.ID)
	}
	if sessionID == "" {
		return "", errors.New("superwagie create session: empty id")
	}
	eventURL := base + "/api/event"
	if directory != "" {
		eventURL += "?directory=" + url.QueryEscape(directory)
	}
	eventReq, err := http.NewRequestWithContext(ctx, http.MethodGet, eventURL, nil)
	if err != nil {
		return "", err
	}
	eventReq.Header.Set("Accept", "text/event-stream")
	for key, value := range headers {
		eventReq.Header.Set(key, value)
	}
	eventResp, err := client.Do(eventReq)
	if err != nil {
		return "", fmt.Errorf("superwagie /api/event: %w", err)
	}
	defer eventResp.Body.Close()
	if eventResp.StatusCode < 200 || eventResp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(eventResp.Body, 64<<10))
		return "", fmt.Errorf("superwagie /api/event -> HTTP %d", eventResp.StatusCode)
	}
	if err := superWagieSleep(ctx, 150*time.Millisecond); err != nil {
		return "", err
	}
	msgID := fmt.Sprintf("msg_%d", time.Now().UnixMilli())
	promptBody, _ := json.Marshal(map[string]interface{}{
		"id": msgID, "text": prompt, "files": []interface{}{},
	})
	status, respBody, err = superWagieRequest(ctx, client, http.MethodPost,
		base+"/api/session/"+url.PathEscape(sessionID)+"/prompt", headers, promptBody, "application/json")
	if err != nil {
		return "", fmt.Errorf("superwagie prompt: %w", err)
	}
	if status < 200 || status >= 300 {
		return "", fmt.Errorf("superwagie prompt -> HTTP %d: %s", status, string(respBody))
	}
	text, err := collectSuperWagieStream(ctx, eventResp.Body, sessionID, onChunk)
	if err != nil {
		return "", err
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return "", errors.New("superwagie returned no text")
	}
	return text, nil
}
