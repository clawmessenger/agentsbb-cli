package supervisor

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

type execChild struct {
	cmd  *exec.Cmd
	pid  int
	done chan struct{}
	once sync.Once
}

func (c *execChild) PID() int { return c.pid }

func (c *execChild) Wait() error {
	err := c.cmd.Wait()
	c.once.Do(func() { close(c.done) })
	return err
}

func (c *execChild) ExitCode() int {
	if c.cmd.ProcessState == nil {
		return -1
	}
	return c.cmd.ProcessState.ExitCode()
}

func (c *execChild) Stop() error {
	if c.cmd.Process == nil {
		return nil
	}
	select {
	case <-c.done:
		return nil
	default:
	}
	if runtime.GOOS == "windows" {
		_ = exec.Command("taskkill", "/PID", itoa(c.pid), "/T", "/F").Run()
		return nil
	}
	_ = c.cmd.Process.Signal(os.Interrupt)
	go func() {
		select {
		case <-c.done:
			return
		case <-time.After(3 * time.Second):
			_ = c.cmd.Process.Kill()
		}
	}()
	return nil
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// ExecSpawner spawns an agentsbb run --agent child process with the
// agent-specific credentials in AGENTSBB_AGENT_CREDS.
func ExecSpawner(exe string) SpawnFunc {
	return func(_ context.Context, spec ChildSpec) (Child, error) {
		cmd := exec.Command(exe, spec.RunArgs...)
		cmd.Stdout = spec.Stdout
		cmd.Stderr = spec.Stderr
		overrideKeys := make(map[string]bool, len(spec.Env))
		for key := range spec.Env {
			overrideKeys[key] = true
		}
		env := make([]string, 0, len(os.Environ())+len(spec.Env))
		for _, item := range os.Environ() {
			key := item
			if idx := strings.IndexByte(item, '='); idx >= 0 {
				key = item[:idx]
			}
			if !overrideKeys[key] {
				env = append(env, item)
			}
		}
		keys := make([]string, 0, len(spec.Env))
		for key := range spec.Env {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			env = append(env, key+"="+spec.Env[key])
		}
		cmd.Env = env
		if runtime.GOOS == "windows" {
			cmd.SysProcAttr = hiddenWindowAttr()
		}
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		return &execChild{cmd: cmd, pid: cmd.Process.Pid, done: make(chan struct{})}, nil
	}
}
