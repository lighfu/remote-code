package host

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Polls often look for several absent threads at once. Share directory listings
// across those lookups without keeping a negative entry for each requested ID.
type codexRolloutIndex struct {
	mu        sync.Mutex
	home      string
	until     time.Time
	remaining int
	dirs      map[string]codexRolloutDir
}

type codexRolloutDir struct {
	modified time.Time
	children []codexRolloutName
}

type codexRolloutName struct {
	name string
	dir  bool
}

var codexRollouts codexRolloutIndex

func findCodexRollout(id string) string {
	return codexRollouts.find(providerHome("codex"), id)
}

func (index *codexRolloutIndex) find(home, id string) string {
	index.mu.Lock()
	defer index.mu.Unlock()
	// Limit both retained names and staleness on filesystems with coarse timestamps.
	if now := time.Now(); home != index.home || !now.Before(index.until) {
		index.home, index.until = home, now.Add(2*time.Second)
		index.dirs = make(map[string]codexRolloutDir)
		index.remaining = 1 << 20
	}
	suffix := "-" + id + ".jsonl"
	for _, root := range []string{"sessions", "archived_sessions"} {
		if found := index.search(filepath.Join(home, root), suffix); found != "" {
			return found
		}
	}
	return ""
}

func (index *codexRolloutIndex) search(dir, suffix string) string {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return ""
	}
	listing, ok := index.dirs[dir]
	if !ok || !listing.modified.Equal(info.ModTime()) {
		entries, err := os.ReadDir(dir)
		listing = codexRolloutDir{modified: info.ModTime()}
		// Budget the path, directory metadata and each name with its slice slot.
		// Large directories are still searched when they don't fit.
		size := len(dir) + 64
		for _, entry := range entries {
			if entry.IsDir() || strings.HasSuffix(entry.Name(), ".jsonl") {
				listing.children = append(listing.children, codexRolloutName{entry.Name(), entry.IsDir()})
				size += len(entry.Name()) + 24
			}
		}
		delete(index.dirs, dir)
		if err == nil && size <= index.remaining {
			index.dirs[dir] = listing
			index.remaining -= size
		}
	}
	// ReadDir is sorted. Descend in that order just as WalkDir does.
	for _, entry := range listing.children {
		if entry.dir {
			if found := index.search(filepath.Join(dir, entry.name), suffix); found != "" {
				return found
			}
		} else if strings.HasSuffix(entry.name, suffix) {
			path := filepath.Join(dir, entry.name)
			if current, err := os.Lstat(path); err == nil && !current.IsDir() {
				return path
			}
		}
	}
	return ""
}
