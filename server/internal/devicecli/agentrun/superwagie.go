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
	superWagieDefaultPort   = "60502"
	superWagieReadyTimeout  = 90 * time.Second
	superWagiePollInterval  = 500 * time.Millisecond
	superWagieMaxRespBytes  = 4 << 20
	superWagieAbortErrorMsg = "superwagie turn aborted"
)

type superWagieConfig struct {
	Port  string
	Dir   string
	Token string
	Exe   string
}

type superWagieFileConfig struct {
	Port  string `json:"port"`
	Dir   string `json:"dir"`
	Token string `json:"token"`
	Exe   string `json:"exe"`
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
	port := strings.TrimSpace(os.Getenv("SUPERWAGIE_PORT"))
	if port == "" {
		port = strings.TrimSpace(file.Port)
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
	exe := strings.TrimSpace(os.Getenv("SUPERWAGIE_EXE"))
	if exe == "" {
		exe = strings.TrimSpace(file.Exe)
	}
	return superWagieConfig{Port: port, Dir: dir, Token: token, Exe: exe}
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
	Type       string `json:"type"`
	Properties struct {
		SessionID string `json:"sessionID"`
		Delta     string `json:"delta"`
		Text      string `json:"text"`
		Error     string `json:"error"`
	} `json:"properties"`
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
		props := event.Properties
		eventSession := strings.TrimSpace(props.SessionID)
		if eventSession != "" && eventSession != sessionID {
			return false, nil
		}
		switch event.Type {
		case "session.text.delta":
			if props.Delta != "" {
				fullText += props.Delta
				if onChunk != nil {
					onChunk(props.Delta)
				}
			}
		case "session.text.ended":
			if props.Text != "" {
				fullText = props.Text
			}
		case "session.error":
			return false, fmt.Errorf("superwagie session error: %s", props.Error)
		case "session.idle":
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
	base := "http://127.0.0.1:" + cfg.Port
	headers := superWagieHeaders(cfg.Token)
	client := &http.Client{}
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
		ID string `json:"id"`
	}
	if json.Unmarshal(respBody, &created) != nil {
		return "", errors.New("superwagie create session: invalid response")
	}
	sessionID := strings.TrimSpace(created.ID)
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
