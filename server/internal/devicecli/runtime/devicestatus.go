package runtime

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
)

const StaleDeviceStatusRequest = 60_000

type DeviceStatusRequest struct {
	RequestID    string
	HasTimestamp bool
	Timestamp    float64
}

type DeviceStatusSession struct {
	SessionKey string `json:"sessionKey"`
	SessionID  string `json:"sessionId"`
	Label      string `json:"label"`
	State      string `json:"state"`
}

type DeviceStatusSnapshot struct {
	Version     string
	AgentName   string
	Sessions    []DeviceStatusSession
	Diagnostics map[string]string
	CronJobs    []interface{}
}

func ParseDeviceStatusRequest(content string) *DeviceStatusRequest {
	var raw map[string]interface{}
	if json.Unmarshal([]byte(content), &raw) != nil || raw == nil {
		return nil
	}
	if raw["msg_type"] != "device_status_request" {
		return nil
	}
	requestID := asTrimmedString(raw["request_id"])
	if requestID == "" {
		requestID = asTrimmedString(raw["requestId"])
	}
	if requestID == "" {
		return nil
	}
	req := &DeviceStatusRequest{RequestID: requestID}
	if ts, ok := raw["timestamp"].(float64); ok && !math.IsNaN(ts) && !math.IsInf(ts, 0) {
		req.Timestamp = ts
		req.HasTimestamp = true
	}
	return req
}

func IsStaleDeviceStatusRequest(request *DeviceStatusRequest, now int64) bool {
	if request == nil || !request.HasTimestamp {
		return false
	}
	tsMs := request.Timestamp
	if tsMs < 1e11 {
		tsMs *= 1000
	}
	return float64(now)-tsMs > StaleDeviceStatusRequest
}

func SessionsFromTable(table map[string]string) []DeviceStatusSession {
	keys := make([]string, 0, len(table))
	for key := range table {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]DeviceStatusSession, 0, len(keys))
	for _, key := range keys {
		out = append(out, DeviceStatusSession{SessionKey: key, SessionID: table[key], Label: key, State: "idle"})
	}
	return out
}

func BuildRuntimeDiagnostics(pid int, uptimeSec, rssBytes float64, agentName string, sessionCount int) map[string]string {
	out := map[string]string{
		"进程 PID": itoaInt(pid),
		"已运行":    FormatUptime(uptimeSec),
		"内存占用":   FormatMegabytes(rssBytes),
		"已登记会话":  itoaInt(sessionCount),
	}
	if agentName != "" {
		out["Agent"] = agentName
	}
	return out
}

func FormatUptime(seconds float64) string {
	total := math.Floor(seconds)
	if total < 0 {
		total = 0
	}
	if total < 60 {
		return fmt.Sprintf("%.0f 秒", total)
	}
	minutes := int64(total) / 60 % 60
	if total < 3600 {
		return fmt.Sprintf("%d 分钟", int64(total)/60)
	}
	hours := int64(total) / 3600 % 24
	days := int64(total) / 86400
	if days > 0 {
		return fmt.Sprintf("%d 天 %d 小时", days, hours)
	}
	return fmt.Sprintf("%d 小时 %d 分", hours, minutes)
}

func FormatMegabytes(bytes float64) string {
	if bytes < 0 {
		bytes = 0
	}
	mb := bytes / (1024 * 1024)
	if mb >= 1024 {
		return fmt.Sprintf("%.1f GB", mb/1024)
	}
	return fmt.Sprintf("%.0f MB", math.Round(mb))
}

func BuildDeviceStatusReport(request *DeviceStatusRequest, snapshot DeviceStatusSnapshot, now int64) string {
	diagnostics := snapshot.Diagnostics
	if diagnostics == nil {
		diagnostics = map[string]string{}
	}
	cronJobs := snapshot.CronJobs
	if cronJobs == nil {
		cronJobs = []interface{}{}
	}
	sessions := snapshot.Sessions
	if sessions == nil {
		sessions = []DeviceStatusSession{}
	}
	var agent interface{}
	if snapshot.AgentName != "" {
		agent = snapshot.AgentName
	}
	data := map[string]interface{}{
		"version": snapshot.Version, "agent": agent, "diagnostics": diagnostics,
		"cron_jobs": cronJobs, "sessions": sessions,
	}
	contentBytes, _ := json.Marshal(map[string]interface{}{"status": "success", "data": data})
	report := map[string]interface{}{
		"msg_type": "device_status_report", "request_id": request.RequestID,
		"timestamp": now, "status": "success", "data": data, "content": string(contentBytes),
	}
	encoded, _ := json.Marshal(report)
	return string(encoded)
}
