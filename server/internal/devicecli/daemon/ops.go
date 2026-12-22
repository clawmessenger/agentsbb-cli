package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	logRotateBytes       = 5 << 20
	watchdogLoopPIDFile  = "watchdog-loop.pid"
	watchdogLoopInterval = 30 * time.Second
)

type StartOptions struct {
	Model   string
	Workdir string
}

type LiveSupervisor struct {
	PID   int
	State *SupervisorState
}

func FindLiveSupervisor(paths Paths) *LiveSupervisor {
	state := ReadState(paths)
	pidFile := ReadPID(paths.PidFile)
	if pidFile > 0 && ProcessAlive(pidFile) {
		var matching *SupervisorState
		if state != nil && state.PID == pidFile {
			matching = state
		}
		return &LiveSupervisor{PID: pidFile, State: matching}
	}
	if state != nil && ProcessAlive(state.PID) {
		return &LiveSupervisor{PID: state.PID, State: state}
	}
	return nil
}

func WriteState(paths Paths, state SupervisorState) error {
	if err := os.MkdirAll(paths.StateDir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(paths.StateFile, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.WriteFile(paths.PidFile, []byte(fmt.Sprintf("%d\n", state.PID)), 0o600)
}

func ClearState(paths Paths) {
	_ = os.Remove(paths.StateFile)
	_ = os.Remove(paths.PidFile)
}

func ClearLock(paths Paths, pid int) {
	owner := ReadPID(paths.LockFile)
	if pid > 0 && owner != 0 && owner != pid {
		return
	}
	_ = os.Remove(paths.LockFile)
}

func resolveWorkdir(workdir string) (string, error) {
	if workdir == "" {
		workdir = os.Getenv("AGENTSBB_WORKDIR")
	}
	if workdir == "" {
		workdir = os.Getenv("CLAWMESSENGER_WORKDIR")
	}
	if workdir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			workdir = home
		}
	}
	if _, err := os.Stat(workdir); err != nil {
		return "", fmt.Errorf("--workdir does not exist: %s", workdir)
	}
	return workdir, nil
}

func prepareLog(paths Paths) (string, error) {
	if err := os.MkdirAll(paths.LogDir, 0o755); err != nil {
		return "", err
	}
	target := filepath.Join(paths.LogDir, "supervisor.log")
	if info, err := os.Stat(target); err == nil && info.Size() > logRotateBytes {
		_ = os.Rename(target, filepath.Join(paths.LogDir, "supervisor.log.1"))
	}
	return target, nil
}

func Start(_ context.Context, paths Paths, opts StartOptions, out, errOut io.Writer) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return StartExe(paths, opts, exe, out, errOut)
}

// StartExe starts a detached background supervisor using an explicit binary.
func StartExe(paths Paths, opts StartOptions, exe string, out, errOut io.Writer) error {
	if running := FindLiveSupervisor(paths); running != nil {
		fmt.Fprintf(out, "already running: supervisor PID %d", running.PID)
		if running.State != nil && len(running.State.Agents) > 0 {
			fmt.Fprintf(out, " (agents: %s)", strings.Join(running.State.Agents, ", "))
		}
		fmt.Fprintln(out)
		fmt.Fprintln(out, "\n  restart with: agentsbb restart\n  stop with:    agentsbb stop")
		return nil
	}
	workdir, err := resolveWorkdir(opts.Workdir)
	if err != nil {
		return err
	}
	logPath, err := prepareLog(paths)
	if err != nil {
		return err
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	args := []string{"run"}
	if opts.Model != "" {
		args = append(args, "--model", opts.Model)
	}
	cmd := exec.Command(exe, args...)
	cmd.Dir = workdir
	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Env = os.Environ()
	cmd.SysProcAttr = detachSysProcAttr()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to start the supervisor: %w", err)
	}
	pid := cmd.Process.Pid
	// Detach from this process; the OS child keeps running.
	_ = cmd.Process.Release()

	_ = os.MkdirAll(paths.StateDir, 0o755)
	_ = os.WriteFile(paths.PidFile, []byte(fmt.Sprintf("%d\n", pid)), 0o600)

	var state *SupervisorState
	for i := 0; i < 40; i++ {
		time.Sleep(250 * time.Millisecond)
		if !ProcessAlive(pid) {
			break
		}
		if current := ReadState(paths); current != nil && current.PID == pid {
			state = current
			break
		}
	}
	if !ProcessAlive(pid) {
		lockOwner := ReadPID(paths.LockFile)
		if lockOwner == 0 || !ProcessAlive(lockOwner) {
			ClearState(paths)
			fmt.Fprintf(errOut, "supervisor exited immediately after start (PID %d). Log tail:\n", pid)
		} else {
			fmt.Fprintf(errOut, "supervisor exited immediately after start (PID %d): another supervisor (PID %d) holds the singleton port lock. Left pid/state files untouched so the live one stays discoverable — stop it with: agentsbb stop\n", pid, lockOwner)
		}
		if data, readErr := os.ReadFile(logPath); readErr == nil {
			tail := strings.TrimSpace(TailLines(string(data), 20))
			if tail != "" {
				for _, line := range strings.Split(tail, "\n") {
					fmt.Fprintln(errOut, "  "+line)
				}
			}
		}
		return errors.New("supervisor failed to stay up")
	}
	fmt.Fprintf(out, "started in the background: supervisor PID %d\n", pid)
	fmt.Fprintf(out, "  exe     : %s\n  workdir : %s\n  log     : %s\n", exe, workdir, logPath)
	if state != nil && len(state.Agents) > 0 {
		fmt.Fprintf(out, "  agents  : %s\n", strings.Join(state.Agents, ", "))
	}
	fmt.Fprintln(out, "  status  : agentsbb status      stop: agentsbb stop")
	fmt.Fprintln(out, "  note    : heartbeats take a few seconds; refresh the device list shortly.")
	return nil
}

func Stop(paths Paths, out, errOut io.Writer) error {
	running := FindLiveSupervisor(paths)
	orphanPID := 0
	if running == nil {
		lockOwner := ReadPID(paths.LockFile)
		if lockOwner > 0 && ProcessAlive(lockOwner) {
			orphanPID = lockOwner
		}
	}
	if running == nil && orphanPID == 0 {
		_, stateErr := os.Stat(paths.StateFile)
		_, pidErr := os.Stat(paths.PidFile)
		stale := stateErr == nil || pidErr == nil
		ClearState(paths)
		ClearLock(paths, 0)
		if stale {
			fmt.Fprintln(out, "no agentsbb supervisor is running (cleared a stale pid/state file).")
		} else {
			fmt.Fprintln(out, "no agentsbb supervisor is running.")
		}
		return nil
	}
	pid := orphanPID
	count := 0
	if running != nil {
		pid = running.PID
		if running.State != nil {
			count = len(running.State.Agents)
		}
		fmt.Fprintf(out, "stopping supervisor PID %d", pid)
		if count > 0 {
			fmt.Fprintf(out, " (and its %d agent process(es))", count)
		}
		fmt.Fprintln(out, "...")
	} else {
		fmt.Fprintf(out, "stopping orphaned supervisor PID %d (holds the singleton port lock, no pid/state file)...\n", pid)
	}
	stopProcess(pid)
	ClearState(paths)
	if !ProcessAlive(pid) {
		ClearLock(paths, pid)
	}
	if ProcessAlive(pid) {
		fmt.Fprintf(errOut, "stop failed: PID %d is still alive — run agentsbb stop again.\n", pid)
		return nil
	}
	fmt.Fprintln(out, "stopped. agent heartbeats stop now; the admin page shows the device offline in ~90s.")
	return nil
}

func Restart(ctx context.Context, paths Paths, opts StartOptions, out, errOut io.Writer) error {
	if err := Stop(paths, out, errOut); err != nil {
		return err
	}
	time.Sleep(time.Second)
	return Start(ctx, paths, opts, out, errOut)
}

// ForceStopPID forcibly terminates a process and waits briefly for it to exit.
func ForceStopPID(pid int) {
	if pid <= 0 || pid == os.Getpid() {
		return
	}
	stopProcess(pid)
}

func Watchdog(ctx context.Context, paths Paths, opts StartOptions, out, errOut io.Writer) (bool, error) {
	if FindLiveSupervisor(paths) != nil {
		return false, nil
	}
	_, stateErr := os.Stat(paths.StateFile)
	_, pidErr := os.Stat(paths.PidFile)
	stale := stateErr == nil || pidErr == nil
	suffix := ""
	if stale {
		suffix = " (stale pid/state left behind)"
	}
	fmt.Fprintf(out, "%s watchdog: supervisor is not running%s; starting it\n", time.Now().UTC().Format(time.RFC3339), suffix)
	if err := Start(ctx, paths, opts, out, errOut); err != nil {
		return false, err
	}
	return true, nil
}

func WatchdogLoop(ctx context.Context, paths Paths, opts StartOptions, out, errOut io.Writer) error {
	if err := os.MkdirAll(paths.StateDir, 0o755); err != nil {
		return err
	}
	lockPath := filepath.Join(paths.StateDir, watchdogLoopPIDFile)
	lockFresh := func() bool {
		info, err := os.Stat(lockPath)
		return err == nil && time.Since(info.ModTime()) <= 2*watchdogLoopInterval
	}
	owner := ReadPID(lockPath)
	if owner > 0 && owner != os.Getpid() && ProcessAlive(owner) && lockFresh() {
		return nil
	}
	writeLock := func() {
		_ = os.WriteFile(lockPath, []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o600)
	}
	writeLock()
	release := func() {
		if ReadPID(lockPath) == os.Getpid() {
			_ = os.Remove(lockPath)
		}
	}
	defer release()
	appendLog := func(line string) {
		logDir := paths.LogDir
		if os.MkdirAll(logDir, 0o755) == nil {
			f, err := os.OpenFile(filepath.Join(logDir, "watchdog.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
			if err == nil {
				_, _ = fmt.Fprintf(f, "%s %s\n", time.Now().UTC().Format(time.RFC3339), line)
				_ = f.Close()
			}
		}
	}
	tick := func() {
		writeLock()
		started, err := Watchdog(ctx, paths, opts, io.Discard, errOut)
		if err != nil {
			appendLog("watchdog loop: start failed: " + strings.ReplaceAll(err.Error(), "\n", " "))
		} else if started {
			appendLog("watchdog loop: supervisor is not running, starting")
		}
	}
	tick()
	ticker := time.NewTicker(watchdogLoopInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			tick()
		}
	}
}
