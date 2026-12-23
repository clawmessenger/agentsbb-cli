// Package api implements the HTTP endpoints used by the device CLI while
// pairing and refreshing its RongCloud credentials.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client talks to the AgentsBB server base URL.
type Client struct {
	BaseURL string
	HTTP    *http.Client
}

func New(baseURL string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		HTTP:    &http.Client{Timeout: 15 * time.Second},
	}
}

type RegisterParams struct {
	Name          string
	AIType        string
	NodeType      string
	Capabilities  []string
	MacAddress    string
	PairingTicket string
	Agents        []string
}

type RegisterResult struct {
	NodeID                 string
	Token                  string
	DeviceCredentialTicket string
	BindingVersion         int
}

type ClaimResult struct {
	DeviceCredentialID string
	DeviceSecret       string
	NodeID             string
	SessionStatus      string
}

type DevicePairingSession struct {
	Ticket          string
	UserCode        string
	VerifyURL       string
	ExpiresAt       string
	IntervalSeconds int
}

type BoundAgent struct {
	Agent  string
	NodeID string
}

type DevicePairingState struct {
	Status      string
	ExpiresAt   string
	BoundAgents []BoundAgent
}

type DeviceControlResult struct {
	Agent        string
	NodeID       string
	DesiredState string
	Version      int
	Restart      bool
}

type AgentCredential struct {
	Agent         string `json:"agent"`
	NodeID        string `json:"nodeId"`
	RongCloudUser string `json:"rongCloudUser"`
	Token         string `json:"token"`
	CredentialID  string `json:"credentialId"`
	DeviceSecret  string `json:"deviceSecret"`
	OpsFor        string `json:"opsFor,omitempty"`
	// Unified-account fields: when the server runs in single-account mode,
	// every agent connects with the user's RongCloud account and routes by
	// MachineID+Agent in the message envelope.
	MachineID      string `json:"machineId,omitempty"`
	UnifiedAccount bool   `json:"unifiedAccount,omitempty"`
	// AgentTargetID is this agent's virtual node RongCloud id, retained for
	// client-side conversation routing while RongCloudUser is the shared user id.
	AgentTargetID string `json:"agentTargetId,omitempty"`
}

type AgentControlState struct {
	Agent           string  `json:"agent"`
	NodeID          string  `json:"nodeId"`
	DesiredState    string  `json:"desiredState"`
	Version         int     `json:"version"`
	AllowPrivate    *bool   `json:"allowPrivate,omitempty"`
	AllowGroup      *bool   `json:"allowGroup,omitempty"`
	AllowDiscussion *bool   `json:"allowDiscussion,omitempty"`
	AllowChatroom   *bool   `json:"allowChatroom,omitempty"`
	AllowFs         *bool   `json:"allowFs,omitempty"`
	BehaviorPrompt  string  `json:"behaviorPrompt,omitempty"`
	WorkDir         *string `json:"workDir,omitempty"`
}

// UnmarshalJSON accepts both the camelCase control response fields and the
// snake_case variants older/newer server versions emit (mirrors
// parseControlPermissions in agent-permissions.ts).
func (a *AgentControlState) UnmarshalJSON(data []byte) error {
	type alias AgentControlState
	var primary alias
	if err := json.Unmarshal(data, &primary); err != nil {
		return err
	}
	var snake struct {
		NodeID          string  `json:"node_id"`
		DesiredState    string  `json:"desired_state"`
		AllowPrivate    *bool   `json:"allow_private"`
		AllowGroup      *bool   `json:"allow_group"`
		AllowDiscussion *bool   `json:"allow_discussion"`
		AllowChatroom   *bool   `json:"allow_chatroom"`
		AllowFs         *bool   `json:"allow_fs"`
		BehaviorPrompt  string  `json:"behavior_prompt"`
		WorkDir         *string `json:"work_dir"`
	}
	if err := json.Unmarshal(data, &snake); err != nil {
		return err
	}
	if primary.NodeID == "" {
		primary.NodeID = snake.NodeID
	}
	if primary.DesiredState == "" {
		primary.DesiredState = snake.DesiredState
	}
	if primary.AllowPrivate == nil {
		primary.AllowPrivate = snake.AllowPrivate
	}
	if primary.AllowGroup == nil {
		primary.AllowGroup = snake.AllowGroup
	}
	if primary.AllowDiscussion == nil {
		primary.AllowDiscussion = snake.AllowDiscussion
	}
	if primary.AllowChatroom == nil {
		primary.AllowChatroom = snake.AllowChatroom
	}
	if primary.AllowFs == nil {
		primary.AllowFs = snake.AllowFs
	}
	if primary.BehaviorPrompt == "" {
		primary.BehaviorPrompt = snake.BehaviorPrompt
	}
	if primary.WorkDir == nil {
		primary.WorkDir = snake.WorkDir
	}
	*a = AgentControlState(primary)
	return nil
}

type ObservedAgentState struct {
	Agent      string `json:"agent"`
	State      string `json:"state"`
	Version    int    `json:"version"`
	Error      string `json:"error,omitempty"`
	CLIPath    string `json:"cliPath,omitempty"`
	CLIVersion string `json:"cliVersion,omitempty"`
}

type DeviceUpgradeIntent struct {
	Generation    int      `json:"generation"`
	TargetVersion string   `json:"targetVersion"`
	AssetName     string   `json:"assetName"`
	SHA256        string   `json:"sha256"`
	Force         bool     `json:"force"`
	Mirrors       []string `json:"mirrors"`
}

type DeviceControlSnapshot struct {
	Agents             []AgentControlState
	OwnerUserID        string
	OwnerUserIDPresent bool
	Upgrade            *DeviceUpgradeIntent
}

type DeviceControlReport struct {
	Version       string
	Platform      string
	Hostname      string
	InstallDir    string
	ServiceReady  *bool
	ServiceDetail string
	Observed      []ObservedAgentState
}

type DeviceUpgradeReport struct {
	Generation       int
	Status           string
	ErrorCode        string
	ErrorDetail      string
	ReportedVersion  string
	ReportedPlatform string
	ReportedHostname string
	InstallDir       string
}

func (c *Client) do(ctx context.Context, method, path string, body interface{}) (map[string]interface{}, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("%s %s: read response: %w", method, path, err)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		detail := ""
		var failure map[string]interface{}
		if json.Unmarshal(raw, &failure) == nil {
			if text, ok := failure["message"].(string); ok && text != "" {
				detail = ": " + text
			} else if text, ok := failure["error"].(string); ok && text != "" {
				detail = ": " + text
			}
		}
		return nil, fmt.Errorf("%s %s: HTTP %d%s", method, path, res.StatusCode, detail)
	}
	var out map[string]interface{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("%s %s: decode response: %w", method, path, err)
	}
	return out, nil
}

// pickMap supports both plain JSON responses and the claw envelope {data:{...}}.
func pickMap(out map[string]interface{}) map[string]interface{} {
	if data, ok := out["data"].(map[string]interface{}); ok {
		return data
	}
	return out
}

func stringField(m map[string]interface{}, key string) string {
	if value, ok := m[key].(string); ok {
		return value
	}
	return ""
}

func (c *Client) Register(ctx context.Context, p RegisterParams) (RegisterResult, error) {
	if p.NodeType == "" {
		p.NodeType = "ai"
	}
	if p.Capabilities == nil {
		p.Capabilities = []string{}
	}
	payload := map[string]interface{}{
		"name":         p.Name,
		"ai_type":      p.AIType,
		"node_type":    p.NodeType,
		"capabilities": p.Capabilities,
		"mac_address":  p.MacAddress,
	}
	if p.PairingTicket != "" {
		payload["pairing_ticket"] = p.PairingTicket
	}
	if len(p.Agents) > 0 {
		payload["agents"] = p.Agents
	}
	out, err := c.do(ctx, http.MethodPost, "/api/ai/register", payload)
	if err != nil {
		return RegisterResult{}, err
	}
	m := pickMap(out)
	result := RegisterResult{
		NodeID:                 stringField(m, "node_id"),
		Token:                  stringField(m, "token"),
		DeviceCredentialTicket: stringField(m, "device_credential_ticket"),
	}
	if v, ok := m["binding_version"].(float64); ok {
		result.BindingVersion = int(v)
	}
	if result.NodeID == "" {
		return RegisterResult{}, fmt.Errorf("POST /api/ai/register: unexpected response shape")
	}
	return result, nil
}

func (c *Client) ClaimPairing(ctx context.Context, ticket, clientClaimKey, idempotencyKey string) (ClaimResult, error) {
	path := "/api/claw/pairing/" + url.PathEscape(ticket) + "/claim"
	out, err := c.do(ctx, http.MethodPost, path, map[string]interface{}{
		"client_claim_key": clientClaimKey,
		"idempotency_key":  idempotencyKey,
	})
	if err != nil {
		return ClaimResult{}, err
	}
	m := pickMap(out)
	result := ClaimResult{
		DeviceCredentialID: stringField(m, "device_credential_id"),
		DeviceSecret:       stringField(m, "device_secret"),
		NodeID:             stringField(m, "node_id"),
	}
	if session, ok := m["session"].(map[string]interface{}); ok {
		result.SessionStatus = stringField(session, "status")
	}
	if result.NodeID == "" {
		return ClaimResult{}, fmt.Errorf("POST %s: unexpected response shape", path)
	}
	return result, nil
}

func (c *Client) RefreshToken(ctx context.Context, nodeID string) (string, error) {
	path := "/api/claw/refresh-token/" + url.PathEscape(nodeID)
	out, err := c.do(ctx, http.MethodPost, path, nil)
	if err != nil {
		return "", err
	}
	m := pickMap(out)
	token := stringField(m, "token")
	if token == "" {
		return "", fmt.Errorf("POST %s: unexpected response shape", path)
	}
	return token, nil
}

func (c *Client) StartDevicePairing(ctx context.Context, machineID, hostname, platform string, agents []string) (DevicePairingSession, error) {
	payload := map[string]interface{}{
		"machine_id": machineID,
		"hostname":   hostname,
		"platform":   platform,
		"agents":     agents,
	}
	out, err := c.do(ctx, http.MethodPost, "/api/claw/pairing/device", payload)
	if err != nil {
		return DevicePairingSession{}, err
	}
	data, ok := out["data"].(map[string]interface{})
	if !ok {
		return DevicePairingSession{}, fmt.Errorf("POST /api/claw/pairing/device: unexpected response shape")
	}
	session := DevicePairingSession{
		Ticket:    stringField(data, "ticket"),
		UserCode:  stringField(data, "user_code"),
		VerifyURL: stringField(data, "verify_url"),
		ExpiresAt: stringField(data, "expires_at"),
	}
	if v, ok := data["interval_seconds"].(float64); ok && v > 0 {
		session.IntervalSeconds = int(v)
	}
	if session.IntervalSeconds <= 0 {
		session.IntervalSeconds = 2
	}
	if session.Ticket == "" || session.UserCode == "" || session.VerifyURL == "" {
		return DevicePairingSession{}, fmt.Errorf("POST /api/claw/pairing/device: unexpected response shape")
	}
	return session, nil
}

func (c *Client) PollDevicePairing(ctx context.Context, ticket string) (DevicePairingState, error) {
	path := "/api/claw/pairing/device/" + url.PathEscape(ticket)
	out, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return DevicePairingState{}, err
	}
	data, ok := out["data"].(map[string]interface{})
	if !ok {
		return DevicePairingState{}, fmt.Errorf("GET %s: unexpected response shape", path)
	}
	state := DevicePairingState{
		Status:    stringField(data, "status"),
		ExpiresAt: stringField(data, "expires_at"),
	}
	if state.Status == "" {
		return DevicePairingState{}, fmt.Errorf("GET %s: unexpected response shape", path)
	}
	if list, ok := data["bound_agents"].([]interface{}); ok {
		for _, item := range list {
			entry, ok := item.(map[string]interface{})
			if !ok {
				continue
			}
			state.BoundAgents = append(state.BoundAgents, BoundAgent{
				Agent:  stringField(entry, "agent"),
				NodeID: stringField(entry, "node_id"),
			})
		}
	}
	return state, nil
}

// SetDeviceControl asks the server to start, stop or restart one bound agent
// on this device; the device supervisor reconciles it on its next poll.
func (c *Client) SetDeviceControl(ctx context.Context, nodeID, credentialID, secret, target, action string) (DeviceControlResult, error) {
	out, err := c.do(ctx, http.MethodPost, "/api/claw/device/control/set", map[string]interface{}{
		"nodeId": nodeID, "credentialId": credentialID, "secret": secret,
		"target": target, "action": action,
	})
	if err != nil {
		return DeviceControlResult{}, err
	}
	data, ok := out["data"].(map[string]interface{})
	if !ok {
		return DeviceControlResult{}, fmt.Errorf("POST /api/claw/device/control/set: unexpected response shape")
	}
	result := DeviceControlResult{
		Agent:        stringField(data, "agent"),
		NodeID:       stringField(data, "nodeId"),
		DesiredState: stringField(data, "desiredState"),
	}
	if v, ok := data["version"].(float64); ok {
		result.Version = int(v)
	}
	if v, ok := data["restart"].(bool); ok {
		result.Restart = v
	}
	if result.Agent == "" {
		return DeviceControlResult{}, fmt.Errorf("POST /api/claw/device/control/set: unexpected response shape")
	}
	return result, nil
}

func (c *Client) GetConfig(ctx context.Context) (string, error) {
	out, err := c.do(ctx, http.MethodGet, "/api/config/rongcloud", nil)
	if err != nil {
		return "", err
	}
	m := pickMap(out)
	appKey := stringField(m, "appKey")
	if appKey == "" {
		return "", fmt.Errorf("GET /api/config/rongcloud: unexpected response shape")
	}
	return appKey, nil
}

func (c *Client) FetchDeviceNodes(ctx context.Context, nodeID, credentialID, secret string) ([]AgentCredential, error) {
	out, err := c.do(ctx, http.MethodPost, "/api/claw/device/nodes", map[string]interface{}{
		"nodeId": nodeID, "credentialId": credentialID, "secret": secret,
	})
	if err != nil {
		return nil, err
	}
	data, ok := out["data"].(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("POST /api/claw/device/nodes: unexpected response shape")
	}
	rawList, ok := data["nodes"].([]interface{})
	if !ok {
		return nil, fmt.Errorf("POST /api/claw/device/nodes: unexpected response shape")
	}
	encoded, err := json.Marshal(rawList)
	if err != nil {
		return nil, err
	}
	var nodes []AgentCredential
	if err := json.Unmarshal(encoded, &nodes); err != nil {
		return nil, fmt.Errorf("POST /api/claw/device/nodes: decode nodes: %w", err)
	}
	return nodes, nil
}

func (c *Client) BindDeviceAgents(ctx context.Context, nodeID, credentialID, secret string, agents []string) error {
	_, err := c.do(ctx, http.MethodPost, "/api/claw/device/bind-agents", map[string]interface{}{
		"nodeId": nodeID, "credentialId": credentialID, "secret": secret, "agents": agents,
	})
	return err
}

// PreinstallDeviceAgents binds virtual agents that have no executable on PATH
// (for example superwagie) with the server's preinstall flag.
func (c *Client) PreinstallDeviceAgents(ctx context.Context, nodeID, credentialID, secret string, agents []string) error {
	_, err := c.do(ctx, http.MethodPost, "/api/claw/device/bind-agents", map[string]interface{}{
		"nodeId": nodeID, "credentialId": credentialID, "secret": secret,
		"agents": agents, "preinstall": true,
	})
	return err
}

func (c *Client) Heartbeat(ctx context.Context, nodeID, credentialID, secret string) error {
	_, err := c.do(ctx, http.MethodPost, "/api/claw/device/heartbeat", map[string]interface{}{
		"nodeId": nodeID, "credentialId": credentialID, "secret": secret,
	})
	return err
}

func (c *Client) FetchDeviceControl(ctx context.Context, nodeID, credentialID, secret string, report DeviceControlReport) (DeviceControlSnapshot, error) {
	payload := map[string]interface{}{
		"nodeId": nodeID, "credentialId": credentialID, "secret": secret,
	}
	if report.Version != "" {
		payload["version"] = report.Version
	}
	if report.Platform != "" {
		payload["platform"] = report.Platform
	}
	if report.Hostname != "" {
		payload["hostname"] = report.Hostname
	}
	if report.InstallDir != "" {
		payload["installDir"] = report.InstallDir
	}
	if report.ServiceReady != nil {
		payload["serviceReady"] = *report.ServiceReady
	}
	if report.ServiceDetail != "" {
		payload["serviceDetail"] = report.ServiceDetail
	}
	if len(report.Observed) > 0 {
		payload["observed"] = report.Observed
	}
	out, err := c.do(ctx, http.MethodPost, "/api/claw/device/control", payload)
	if err != nil {
		return DeviceControlSnapshot{}, err
	}
	data, ok := out["data"].(map[string]interface{})
	if !ok {
		return DeviceControlSnapshot{}, fmt.Errorf("POST /api/claw/device/control: unexpected response shape")
	}
	rawAgents, ok := data["agents"].([]interface{})
	if !ok {
		return DeviceControlSnapshot{}, fmt.Errorf("POST /api/claw/device/control: unexpected response shape")
	}
	encoded, err := json.Marshal(rawAgents)
	if err != nil {
		return DeviceControlSnapshot{}, err
	}
	var agents []AgentControlState
	if err := json.Unmarshal(encoded, &agents); err != nil {
		return DeviceControlSnapshot{}, fmt.Errorf("POST /api/claw/device/control: decode agents: %w", err)
	}
	ownerUserID, ownerPresent := data["ownerUserId"].(string)
	snapshot := DeviceControlSnapshot{Agents: agents, OwnerUserID: ownerUserID, OwnerUserIDPresent: ownerPresent}
	if upgrade, ok := data["upgrade"].(map[string]interface{}); ok {
		if _, hasGeneration := upgrade["generation"].(float64); hasGeneration {
			encoded, err := json.Marshal(upgrade)
			if err == nil {
				var intent DeviceUpgradeIntent
				if json.Unmarshal(encoded, &intent) == nil {
					snapshot.Upgrade = &intent
				}
			}
		}
	}
	return snapshot, nil
}

func (c *Client) ReportDeviceUpgrade(ctx context.Context, nodeID, credentialID, secret string, report DeviceUpgradeReport) error {
	payload := map[string]interface{}{
		"nodeId": nodeID, "credentialId": credentialID, "secret": secret,
		"generation": report.Generation, "status": report.Status,
	}
	if report.ErrorCode != "" {
		payload["errorCode"] = report.ErrorCode
	}
	if report.ErrorDetail != "" {
		payload["errorDetail"] = report.ErrorDetail
	}
	if report.ReportedVersion != "" {
		payload["reportedVersion"] = report.ReportedVersion
	}
	if report.ReportedPlatform != "" {
		payload["reportedPlatform"] = report.ReportedPlatform
	}
	if report.ReportedHostname != "" {
		payload["reportedHostname"] = report.ReportedHostname
	}
	if report.InstallDir != "" {
		payload["installDir"] = report.InstallDir
	}
	_, err := c.do(ctx, http.MethodPost, "/api/claw/device/upgrade/report", payload)
	if err != nil && strings.Contains(err.Error(), "HTTP 409") {
		return nil
	}
	return err
}

type NodeFileUploadResult struct {
	URL      string `json:"url"`
	Key      string `json:"key"`
	Filename string `json:"filename"`
	Type     string `json:"type"`
	Size     int64  `json:"size"`
}

// UploadNodeFile uploads an agent-produced file to POST /api/claw/node-files.
// The device credential travels as multipart fields alongside the file.
func (c *Client) UploadNodeFile(ctx context.Context, nodeID, credentialID, secret, filename string, data []byte) (NodeFileUploadResult, error) {
	var result NodeFileUploadResult
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for _, field := range []struct{ name, value string }{
		{"nodeId", nodeID}, {"credentialId", credentialID}, {"secret", secret},
	} {
		if err := writer.WriteField(field.name, field.value); err != nil {
			return result, err
		}
	}
	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		return result, err
	}
	if _, err := part.Write(data); err != nil {
		return result, err
	}
	if err := writer.Close(); err != nil {
		return result, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/api/claw/node-files", &body)
	if err != nil {
		return result, err
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Minute}
	} else {
		copied := *client
		copied.Timeout = 2 * time.Minute
		client = &copied
	}
	res, err := client.Do(req)
	if err != nil {
		return result, fmt.Errorf("POST /api/claw/node-files: %w", err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return result, fmt.Errorf("POST /api/claw/node-files: read response: %w", err)
	}
	var parsed map[string]interface{}
	parseErr := json.Unmarshal(raw, &parsed)
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		detail := ""
		if parseErr == nil {
			if message, ok := parsed["message"].(string); ok && message != "" {
				detail = ": " + message
			}
		}
		return result, fmt.Errorf("POST /api/claw/node-files: HTTP %d%s", res.StatusCode, detail)
	}
	if parseErr != nil {
		return result, fmt.Errorf("POST /api/claw/node-files: decode response: %w", parseErr)
	}
	dataMap := pickMap(parsed)
	result.URL = stringField(dataMap, "url")
	result.Key = stringField(dataMap, "key")
	result.Filename = stringField(dataMap, "filename")
	result.Type = stringField(dataMap, "type")
	if size, ok := dataMap["size"].(float64); ok {
		result.Size = int64(size)
	}
	if result.URL == "" {
		message, _ := parsed["message"].(string)
		if message == "" {
			message = "unexpected response shape"
		}
		return result, fmt.Errorf("POST /api/claw/node-files: %s", message)
	}
	return result, nil
}

// AgentMessageSendParams is the request body for POST /api/claw/agent-messages.
// The server authenticates the source agent via the device credential fields
// (nodeId/credentialId/secret) and resolves the target from To (a node_id or
// virtual agent rc id).
type AgentMessageSendParams struct {
	NodeID         string
	CredentialID   string
	Secret         string
	To             string
	SessionID      string
	ReplySessionID string
	Content        string
	TimeoutSeconds int
}

type AgentMessageSendResult struct {
	RequestID string
	Status    string
}

// AgentMessageStatus is one poll of a pending request. Status is one of
// pending, completed, failed, timeout or cancelled.
type AgentMessageStatus struct {
	RequestID          string
	Status             string
	Reply              string
	SessionID          string
	ReplySessionID     string
	ResponderSessionID string
	Error              string
}

// SendAgentMessage starts an authenticated agent-to-agent message.
func (c *Client) SendAgentMessage(ctx context.Context, p AgentMessageSendParams) (AgentMessageSendResult, error) {
	payload := map[string]interface{}{
		"nodeId": p.NodeID, "credentialId": p.CredentialID, "secret": p.Secret,
		"to": p.To, "sessionId": p.SessionID, "replySessionId": p.ReplySessionID,
		"content": p.Content, "timeoutSeconds": p.TimeoutSeconds,
	}
	out, err := c.do(ctx, http.MethodPost, "/api/claw/agent-messages", payload)
	if err != nil {
		return AgentMessageSendResult{}, err
	}
	m := pickMap(out)
	result := AgentMessageSendResult{
		RequestID: stringField(m, "requestId"),
		Status:    stringField(m, "status"),
	}
	if result.RequestID == "" {
		return AgentMessageSendResult{}, fmt.Errorf("POST /api/claw/agent-messages: unexpected response shape")
	}
	if result.Status == "" {
		result.Status = "pending"
	}
	return result, nil
}

// GetAgentMessage polls POST /api/claw/agent-messages/status for one request.
func (c *Client) GetAgentMessage(ctx context.Context, nodeID, credentialID, secret, requestID string) (AgentMessageStatus, error) {
	out, err := c.do(ctx, http.MethodPost, "/api/claw/agent-messages/status", map[string]interface{}{
		"nodeId": nodeID, "credentialId": credentialID, "secret": secret, "requestId": requestID,
	})
	if err != nil {
		return AgentMessageStatus{}, err
	}
	m := pickMap(out)
	status := AgentMessageStatus{
		RequestID:          stringField(m, "requestId"),
		Status:             stringField(m, "status"),
		Reply:              stringField(m, "reply"),
		SessionID:          stringField(m, "sessionId"),
		ReplySessionID:     stringField(m, "replySessionId"),
		ResponderSessionID: stringField(m, "responderSessionId"),
		Error:              stringField(m, "error"),
	}
	if status.RequestID == "" {
		return AgentMessageStatus{}, fmt.Errorf("POST /api/claw/agent-messages/status: unexpected response shape")
	}
	return status, nil
}
