// Package artifacts detects files produced by an agent turn by diffing workdir
// snapshots taken before and after the turn. Mirrors artifacts.ts.
package artifacts

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type WorkdirSnapshot map[string]int64

type ProducedArtifact struct {
	Path string
	Name string
	Size int64
	Ext  string
}

type CollectOptions struct {
	MaxDepth     int
	MaxEntries   int
	MaxFileBytes int64
	MaxFiles     int
}

func DefaultCollectOptions() CollectOptions {
	return CollectOptions{
		MaxDepth:     4,
		MaxEntries:   4000,
		MaxFileBytes: 25 << 20,
		MaxFiles:     8,
	}
}

func normalizeOptions(options CollectOptions) CollectOptions {
	defaults := DefaultCollectOptions()
	if options.MaxDepth <= 0 {
		options.MaxDepth = defaults.MaxDepth
	}
	if options.MaxEntries <= 0 {
		options.MaxEntries = defaults.MaxEntries
	}
	if options.MaxFileBytes <= 0 {
		options.MaxFileBytes = defaults.MaxFileBytes
	}
	if options.MaxFiles <= 0 {
		options.MaxFiles = defaults.MaxFiles
	}
	return options
}

var ignoredDirs = map[string]bool{
	"node_modules": true, ".git": true, ".hg": true, ".svn": true,
	"dist": true, "build": true, "out": true, "coverage": true,
	".next": true, ".nuxt": true, ".turbo": true, ".cache": true,
	"__pycache__": true, "venv": true, ".venv": true,
	".idea": true, ".vscode": true,
}

var artifactExtensions = map[string]bool{
	".html": true, ".htm": true, ".md": true, ".markdown": true, ".txt": true,
	".csv": true, ".tsv": true, ".json": true, ".yaml": true, ".yml": true,
	".xml": true, ".svg": true, ".pdf": true, ".ipynb": true,
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true,
	".bmp": true, ".ico": true,
	".xlsx": true, ".xls": true, ".docx": true, ".doc": true,
	".pptx": true, ".ppt": true,
	".zip": true, ".gz": true, ".tar": true,
	".py": true, ".js": true, ".mjs": true, ".cjs": true, ".ts": true,
	".tsx": true, ".jsx": true, ".css": true, ".scss": true,
	".go": true, ".rs": true, ".java": true, ".kt": true, ".rb": true,
	".php": true, ".c": true, ".cpp": true, ".h": true, ".hpp": true,
	".sh": true, ".ps1": true, ".bat": true, ".sql": true,
	".toml": true, ".ini": true, ".cfg": true, ".conf": true,
}

var previewableExtensions = map[string]bool{
	".html": true, ".htm": true, ".md": true, ".markdown": true, ".txt": true,
	".csv": true, ".tsv": true, ".json": true, ".yaml": true, ".yml": true,
	".xml": true, ".svg": true, ".pdf": true,
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true,
	".bmp": true, ".ico": true,
}

func IsPreviewableArtifact(name string) bool {
	return previewableExtensions[strings.ToLower(filepath.Ext(name))]
}

func shouldIgnoreDir(name string) bool {
	return strings.HasPrefix(name, ".") || ignoredDirs[name]
}

func isOwnScratchFile(name string) bool {
	return strings.HasPrefix(name, "cm-revise-")
}

type walkState struct {
	options   CollectOptions
	visited   int
	exhausted bool
	visit     func(relPath, absolutePath string)
}

func walk(root, current string, depth int, state *walkState) {
	if depth > state.options.MaxDepth || state.exhausted {
		return
	}
	entries, err := os.ReadDir(current)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if state.exhausted {
			return
		}
		state.visited++
		if state.visited > state.options.MaxEntries {
			state.exhausted = true
			return
		}
		name := entry.Name()
		absolute := filepath.Join(current, name)
		if entry.IsDir() {
			if shouldIgnoreDir(name) {
				continue
			}
			walk(root, absolute, depth+1, state)
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if strings.HasPrefix(name, ".") || isOwnScratchFile(name) {
			continue
		}
		rel, err := filepath.Rel(root, absolute)
		if err != nil {
			continue
		}
		state.visit(rel, absolute)
	}
}

// SnapshotWorkdir records relative path -> mtimeMs for every candidate file
// under root. Missing/unreadable directories yield an empty snapshot.
func SnapshotWorkdir(root string, options CollectOptions) WorkdirSnapshot {
	snapshot := WorkdirSnapshot{}
	if root == "" {
		return snapshot
	}
	options = normalizeOptions(options)
	walk(root, root, 0, &walkState{options: options, visit: func(rel, absolute string) {
		info, err := os.Stat(absolute)
		if err != nil {
			return
		}
		snapshot[rel] = info.ModTime().UnixMilli()
	}})
	return snapshot
}

// CollectProducedArtifacts returns new or rewritten artifacts, newest first,
// bounded to MaxFiles.
func CollectProducedArtifacts(root string, before WorkdirSnapshot, options CollectOptions) []ProducedArtifact {
	if root == "" {
		return nil
	}
	options = normalizeOptions(options)
	type candidate struct {
		artifact ProducedArtifact
		mtimeMs  int64
	}
	candidates := make([]candidate, 0)
	walk(root, root, 0, &walkState{options: options, visit: func(rel, absolute string) {
		if len(candidates) > options.MaxFiles*8 {
			return
		}
		ext := strings.ToLower(filepath.Ext(rel))
		if !artifactExtensions[ext] {
			return
		}
		info, err := os.Stat(absolute)
		if err != nil {
			return
		}
		if !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > options.MaxFileBytes {
			return
		}
		mtimeMs := info.ModTime().UnixMilli()
		if previous, exists := before[rel]; exists && mtimeMs <= previous+1 {
			return
		}
		name := filepath.Base(rel)
		if name == "." || name == string(filepath.Separator) {
			name = rel
		}
		candidates = append(candidates, candidate{
			artifact: ProducedArtifact{Path: absolute, Name: name, Size: info.Size(), Ext: ext},
			mtimeMs:  mtimeMs,
		})
	}})
	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].mtimeMs > candidates[j].mtimeMs })
	if len(candidates) > options.MaxFiles {
		candidates = candidates[:options.MaxFiles]
	}
	out := make([]ProducedArtifact, len(candidates))
	for i, item := range candidates {
		out[i] = item.artifact
	}
	return out
}
