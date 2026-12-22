// Package daemon reads the device supervisor state files shared with the
// TypeScript CLI (~/.agentsbb/supervisor.json, supervisor.pid,
// supervisor.lock and logs/supervisor*.log).
package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/state"
)

type Paths struct {
	StateDir  string
	LogDir    string
	PidFile   string
	StateFile string
	LockFile  string
}

func DefaultPaths() Paths {
	stateDir := state.StateHome()
	return Paths{
		StateDir:  stateDir,
		LogDir:    filepath.Join(stateDir, "logs"),
		PidFile:   filepath.Join(stateDir, "supervisor.pid"),
		StateFile: filepath.Join(stateDir, "supervisor.json"),
		LockFile:  filepath.Join(stateDir, "supervisor.lock"),
	}
}

type SupervisorState struct {
	PID       int      `json:"pid"`
	StartedAt int64    `json:"startedAt"`
	ExecPath  string   `json:"execPath"`
	Cwd       string   `json:"cwd"`
	Model     string   `json:"model,omitempty"`
	Agents    []string `json:"agents"`
	Version   string   `json:"version,omitempty"`
}

type StatusReport struct {
	Running   bool
	Stale     bool
	PID       int
	StartedAt int64
	UptimeMs  int64
	Agents    []string
	Model     string
	ExecPath  string
	Cwd       string
	Logs      []string
	Autostart string
	Note      string
	OrphanPID int
}

func ReadState(paths Paths) *SupervisorState {
	data, err := os.ReadFile(paths.StateFile)
	if err != nil {
		return nil
	}
	var st SupervisorState
	if json.Unmarshal(data, &st) != nil || st.PID <= 0 {
		return nil
	}
	if st.Agents == nil {
		st.Agents = []string{}
	}
	return &st
}

func ReadPID(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, string(data))
	if digits == "" {
		return 0
	}
	pid, err := strconv.Atoi(digits)
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

func LogFiles(paths Paths) []string {
	entries, err := os.ReadDir(paths.LogDir)
	if err != nil {
		return nil
	}
	type logEntry struct {
		path  string
		mtime time.Time
	}
	var found []logEntry
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "supervisor") || !strings.HasSuffix(name, ".log") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		found = append(found, logEntry{path: filepath.Join(paths.LogDir, name), mtime: info.ModTime()})
	}
	sort.Slice(found, func(i, j int) bool { return found[i].mtime.After(found[j].mtime) })
	out := make([]string, 0, len(found))
	for _, item := range found {
		out = append(out, item.path)
	}
	return out
}

func Status(paths Paths) StatusReport {
	report := StatusReport{Logs: LogFiles(paths), Agents: []string{}, Autostart: AutostartDescription(paths)}
	st := ReadState(paths)
	pidFile := ReadPID(paths.PidFile)
	lockPid := ReadPID(paths.LockFile)

	liveState := st != nil && ProcessAlive(st.PID)
	livePID := pidFile > 0 && ProcessAlive(pidFile)
	switch {
	case liveState:
		report.Running = true
		report.PID = st.PID
		report.StartedAt = st.StartedAt
		report.ExecPath = st.ExecPath
		report.Cwd = st.Cwd
		report.Model = st.Model
		report.Agents = append([]string{}, st.Agents...)
	case livePID:
		report.Running = true
		report.PID = pidFile
		if st != nil && st.PID == pidFile {
			report.StartedAt = st.StartedAt
			report.ExecPath = st.ExecPath
			report.Cwd = st.Cwd
			report.Model = st.Model
			report.Agents = append([]string{}, st.Agents...)
		}
	default:
		report.Stale = st != nil || pidFile > 0
		if lockPid > 0 && ProcessAlive(lockPid) {
			report.OrphanPID = lockPid
		}
	}
	if report.Running && report.StartedAt > 0 {
		if up := time.Now().UnixMilli() - report.StartedAt; up > 0 {
			report.UptimeMs = up
		}
	}
	if report.Running && pidFile > 0 && pidFile != report.PID && ProcessAlive(pidFile) {
		report.Note = fmt.Sprintf("supervisor pid file points to %d while state reports %d", pidFile, report.PID)
	}
	return report
}

func FormatStatus(report StatusReport, paths Paths) string {
	var lines []string
	if report.Running {
		up := ""
		if report.UptimeMs > 0 {
			up = ", up " + formatDuration(report.UptimeMs)
		}
		lines = append(lines, fmt.Sprintf("daemon : running in the background (PID %d%s)", report.PID, up))
		if report.ExecPath != "" {
			lines = append(lines, "exe    : "+report.ExecPath)
		}
		if len(report.Agents) > 0 {
			lines = append(lines, fmt.Sprintf("agents : %d (%s)", len(report.Agents), strings.Join(report.Agents, ", ")))
		} else {
			lines = append(lines, "agents : unknown (supervisor has not reported yet)")
		}
		if report.Model != "" {
			lines = append(lines, "model  : "+report.Model)
		}
		if report.Cwd != "" {
			lines = append(lines, "workdir: "+report.Cwd)
		}
	} else {
		lines = append(lines, "daemon : not running in the background (agents should be offline)")
		if report.OrphanPID > 0 {
			lines = append(lines, fmt.Sprintf("         an orphaned supervisor (PID %d) still holds the singleton", report.OrphanPID))
			lines = append(lines, "         port lock — pid/state files do not list it. agentsbb start will keep being")
			lines = append(lines, "         refused. Run agentsbb stop to stop it, then agentsbb start.")
		}
		if report.Stale {
			lines = append(lines, "         a stale pid/state file was left behind (a previous crash or kill -9);")
			lines = append(lines, "         run agentsbb stop to clear it, then agentsbb start.")
		}
		lines = append(lines, "         start it with: agentsbb start")
	}
	logShown := paths.LogDir
	if len(report.Logs) > 0 {
		logShown = report.Logs[0]
	}
	lines = append(lines, "logs   : "+logShown)
	autostart := report.Autostart
	if autostart == "" {
		autostart = "not configured (agentsbb install-service)"
	}
	lines = append(lines, "autostart: "+autostart)
	if report.Note != "" {
		lines = append(lines, "note   : "+report.Note)
	}
	return strings.Join(lines, "\n") + "\n"
}

func LatestLog(paths Paths) (string, error) {
	logs := LogFiles(paths)
	if len(logs) == 0 {
		return "", errors.New("no supervisor logs found at " + paths.LogDir)
	}
	return logs[0], nil
}

func TailLines(text string, count int) string {
	if count <= 0 {
		count = 40
	}
	all := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(all) > 0 && all[len(all)-1] == "" {
		all = all[:len(all)-1]
	}
	if len(all) > count {
		all = all[len(all)-count:]
	}
	return strings.Join(all, "\n") + "\n"
}

func formatDuration(ms int64) string {
	if ms < 0 {
		return "?"
	}
	seconds := ms / 1000
	if seconds < 60 {
		return fmt.Sprintf("%ds", seconds)
	}
	minutes := seconds / 60
	if minutes < 60 {
		return fmt.Sprintf("%dm%02ds", minutes, seconds%60)
	}
	hours := minutes / 60
	if hours < 24 {
		return fmt.Sprintf("%dh%02dm", hours, minutes%60)
	}
	return fmt.Sprintf("%dd%02dh", hours/24, hours%24)
}
