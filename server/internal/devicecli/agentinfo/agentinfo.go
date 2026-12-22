// Package agentinfo probes and caches the local agent CLI executable paths and
// self-reported versions shown in the device detail panel. Mirrors
// packages/agentsbb-cli/src/agent-runtime-info.ts.
package agentinfo

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agentrun"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agents"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/state"
)

type Info struct {
	Agent      string
	CLIPath    string
	CLIVersion string
}

type cacheEntry struct {
	CLIPath    string `json:"cliPath,omitempty"`
	CLIVersion string `json:"cliVersion,omitempty"`
}

type cacheFile struct {
	Version  int                   `json:"version"`
	ProbedAt int64                 `json:"probedAt"`
	Agents   map[string]cacheEntry `json:"agents"`
}

const (
	DefaultTTL       = 6 * time.Hour
	DefaultTimeout   = 6 * time.Second
	maxVersionOutput = 64 * 1024
)

func DefaultPath() string {
	return filepath.Join(state.StateHome(), "agent-cli-info.json")
}

// AgentCLICommand maps the logical agent key to the executable name it runs.
func AgentCLICommand(agent string) string {
	if agent == "ops" {
		return "opencode"
	}
	return agent
}

var semverRE = regexp.MustCompile(`\bv?(\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?)\b`)

// ParseCLIVersion extracts a semver from `--version` output. The line that
// mentions the CLI name wins, then the first semver, then the first line
// truncated to 48 runes.
func ParseCLIVersion(raw, hint string) string {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	lines := make([]string, 0)
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	if hint != "" {
		needle := strings.ToLower(hint)
		for _, line := range lines {
			if !strings.Contains(strings.ToLower(line), needle) {
				continue
			}
			if match := semverRE.FindStringSubmatch(line); match != nil {
				return match[1]
			}
		}
	}
	for _, line := range lines {
		if match := semverRE.FindStringSubmatch(line); match != nil {
			return match[1]
		}
	}
	runes := []rune(lines[0])
	if len(runes) > 48 {
		runes = runes[:48]
	}
	return string(runes)
}

func readCache(path string) *cacheFile {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var parsed cacheFile
	if json.Unmarshal(data, &parsed) != nil || parsed.Version != 1 || parsed.ProbedAt == 0 || parsed.Agents == nil {
		return nil
	}
	return &parsed
}

func fileExists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

type Options struct {
	Path       string
	TTL        time.Duration
	Timeout    time.Duration
	Discover   func() []agents.AgentInfo
	RunVersion func(execPath string, timeout time.Duration) string
	FileExists func(string) bool
	Now        func() time.Time
	Logf       func(string)
}

type Probe struct {
	path       string
	ttl        time.Duration
	timeout    time.Duration
	discover   func() []agents.AgentInfo
	runVersion func(string, time.Duration) string
	fileExists func(string) bool
	now        func() time.Time
	logf       func(string)

	mu      sync.Mutex
	cache   *cacheFile
	probing bool
}

func NewProbe(opts Options) *Probe {
	p := &Probe{
		path: opts.Path, ttl: opts.TTL, timeout: opts.Timeout,
		discover: opts.Discover, runVersion: opts.RunVersion,
		fileExists: opts.FileExists, now: opts.Now, logf: opts.Logf,
	}
	if p.path == "" {
		p.path = DefaultPath()
	}
	if p.ttl <= 0 {
		p.ttl = DefaultTTL
	}
	if p.timeout <= 0 {
		p.timeout = DefaultTimeout
	}
	if p.discover == nil {
		p.discover = func() []agents.AgentInfo { return agents.Discover(nil) }
	}
	if p.runVersion == nil {
		p.runVersion = RunVersionCommand
	}
	if p.fileExists == nil {
		p.fileExists = fileExists
	}
	if p.now == nil {
		p.now = time.Now
	}
	if p.logf == nil {
		p.logf = func(string) {}
	}
	p.cache = readCache(p.path)
	return p
}

// Snapshot returns cached non-empty CLI facts whose binary still exists.
func (p *Probe) Snapshot() map[string]Info {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := map[string]Info{}
	if p.cache == nil {
		return out
	}
	for agent, entry := range p.cache.Agents {
		if entry.CLIVersion == "" {
			continue
		}
		if entry.CLIPath != "" && !p.fileExists(entry.CLIPath) {
			continue
		}
		out[agent] = Info{Agent: agent, CLIPath: entry.CLIPath, CLIVersion: entry.CLIVersion}
	}
	return out
}

func (p *Probe) freshLocked(now time.Time) bool {
	return p.cache != nil && now.Sub(time.UnixMilli(p.cache.ProbedAt)) < p.ttl
}

func (p *Probe) entryDeadLocked(agent string) bool {
	if p.cache == nil {
		return false
	}
	entry, ok := p.cache.Agents[agent]
	return ok && entry.CLIPath != "" && !p.fileExists(entry.CLIPath)
}

// Refresh kicks off a background probe when the cache is stale, empty for any
// requested agent, or points at a removed executable.
func (p *Probe) Refresh(wantedAgents []string, force bool) {
	wanted := make([]string, 0, len(wantedAgents))
	seen := map[string]bool{}
	for _, agent := range wantedAgents {
		agent = strings.TrimSpace(agent)
		if agent == "" || seen[agent] {
			continue
		}
		seen[agent] = true
		wanted = append(wanted, agent)
	}
	if len(wanted) == 0 {
		return
	}
	p.mu.Lock()
	if p.probing {
		p.mu.Unlock()
		return
	}
	missing := false
	for _, agent := range wanted {
		entry := cacheEntry{}
		if p.cache != nil {
			entry = p.cache.Agents[agent]
		}
		if entry.CLIVersion == "" || p.entryDeadLocked(agent) {
			missing = true
			break
		}
	}
	if !force && !missing && p.freshLocked(p.now()) {
		p.mu.Unlock()
		return
	}
	p.probing = true
	p.mu.Unlock()

	go func() {
		probedAt := p.now().UnixMilli()
		infos := p.probe(wanted)
		p.mu.Lock()
		prevAgents := map[string]cacheEntry{}
		if p.cache != nil {
			prevAgents = p.cache.Agents
		}
		prevUsable := func(prev cacheEntry) bool {
			return prev.CLIVersion != "" && (prev.CLIPath == "" || p.fileExists(prev.CLIPath))
		}
		merged := map[string]cacheEntry{}
		for _, info := range infos {
			prev := prevAgents[info.Agent]
			carry := prevUsable(prev)
			entry := cacheEntry{CLIPath: info.CLIPath, CLIVersion: info.CLIVersion}
			if entry.CLIPath == "" && carry {
				entry.CLIPath = prev.CLIPath
			}
			if entry.CLIVersion == "" && carry {
				entry.CLIVersion = prev.CLIVersion
			}
			merged[info.Agent] = entry
		}
		for agent, prev := range prevAgents {
			if _, exists := merged[agent]; exists {
				continue
			}
			if prevUsable(prev) {
				merged[agent] = prev
			}
		}
		next := &cacheFile{Version: 1, ProbedAt: probedAt, Agents: merged}
		p.cache = next
		p.mu.Unlock()
		data, err := json.MarshalIndent(next, "", "  ")
		if err == nil {
			err = os.WriteFile(p.path, append(data, '\n'), 0o644)
		}
		if err != nil {
			p.logf("agent cli info: cache write failed (" + err.Error() + ")")
		}
		p.mu.Lock()
		p.probing = false
		p.mu.Unlock()
	}()
}

func (p *Probe) probe(wanted []string) []Info {
	discovered := p.discover()
	pathByCLI := map[string]string{}
	for _, info := range discovered {
		pathByCLI[info.Name] = info.Path
	}
	out := make([]Info, len(wanted))
	var wg sync.WaitGroup
	for i, agent := range wanted {
		cli := AgentCLICommand(agent)
		cliPath := pathByCLI[cli]
		if cliPath == "" {
			continue
		}
		wg.Add(1)
		go func(index int, agent, cli, cliPath string) {
			defer wg.Done()
			output := p.runVersion(cliPath, p.timeout)
			out[index] = Info{Agent: agent, CLIPath: cliPath, CLIVersion: ParseCLIVersion(output, cli)}
		}(i, agent, cli, cliPath)
	}
	wg.Wait()
	filtered := make([]Info, 0, len(out))
	for _, info := range out {
		if info.CLIPath != "" {
			filtered = append(filtered, info)
		}
	}
	return filtered
}

// RunVersionCommand executes `<cli> --version` and merges stdout+stderr,
// ignoring the exit status (some shims print a valid version then exit non-0).
func RunVersionCommand(execPath string, timeout time.Duration) string {
	inv := agentrun.BuildSpawnInvocation(execPath, []string{"--version"})
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, inv.File, inv.Args...)
	cmd.Env = os.Environ()
	if attr := hiddenProcAttr(); attr != nil {
		cmd.SysProcAttr = attr
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil && stdout.Len() == 0 && stderr.Len() == 0 {
		return ""
	}
	combined := stdout.String()
	if stderr.Len() > 0 {
		if combined != "" && !strings.HasSuffix(combined, "\n") {
			combined += "\n"
		}
		combined += stderr.String()
	}
	if len(combined) > maxVersionOutput {
		combined = combined[:maxVersionOutput]
	}
	return combined
}
