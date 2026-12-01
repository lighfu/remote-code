package host

import (
	"os"
	"strings"
	"time"
)

type detailChange uint8

const (
	detailUsage detailChange = 1 << iota // The same usage record feeds context and cache.
	detailGit
	detailPersisted // An incremental transcript scan already observed new usage.
)

const sessionUsageFlushWait = 1500 * time.Millisecond

func (s *Store) noteSessionDetails(id string, changed detailChange) {
	if changed != 0 && s.detailsChanged != nil {
		s.detailsChanged(id, changed)
	}
}

// Each active session has one worker. Events arriving during a scan schedule
// another pass, and a continuous stream cannot postpone the first refresh.
func (a *App) queueSessionDetails(id string, changed detailChange) {
	a.detailMu.Lock()
	defer a.detailMu.Unlock()
	prior, running := a.pendingDetails[id]
	a.pendingDetails[id] = prior | changed
	if !running && !a.startTask(func() { a.refreshSessionDetails(id) }) {
		delete(a.pendingDetails, id)
	}
}

func (a *App) refreshSessionDetails(id string) {
	var waiting *pendingUsageFile
	pollAtInterval(a.taskCtx.Done(), 300*time.Millisecond, false, func(bool) bool {
		a.detailMu.Lock()
		fields := a.pendingDetails[id]
		a.pendingDetails[id] = 0
		a.detailMu.Unlock()
		rec := a.Store.infoRecord(id)
		a.Store.mu.RLock()
		observed := len(a.Store.listeners) != 0
		a.Store.mu.RUnlock()
		if rec == nil || B(rec.Info, "archived") {
			waiting = nil
		} else {
			key := contextKey(rec.Info)
			if !observed || waiting != nil && waiting.key != key {
				waiting = nil
			}
			names := []string{}
			if fields&detailUsage != 0 {
				a.invalidateSessionContext(key)
				if observed && waiting == nil {
					waiting = newPendingUsageFile(rec)
				}
			}
			if fields&detailGit != 0 {
				gitSnapshots.invalidateWorktree(S(rec.Info, "cwd"))
				names = append(names, "git")
			}
			if fields&detailPersisted != 0 || waiting != nil && waiting.ready(a.Config.Raw) {
				if fields&detailPersisted == 0 && waiting.path != "" {
					a.readSessionAnalytics(rec)
				}
				a.invalidateSessionContext(key)
				names = append(names, "context", "cache")
				waiting = nil
			}
			if observed && len(names) != 0 {
				a.Store.Emit(M{"type": "session_details", "sessionId": id, "cwd": rec.Info["cwd"], "fields": names})
			}
		}
		a.detailMu.Lock()
		pending := a.pendingDetails[id] != 0 || waiting != nil
		if !pending {
			delete(a.pendingDetails, id)
		}
		a.detailMu.Unlock()
		return pending
	})
}

// The live RPC can arrive just before a provider appends its usage record.
// Let the writer catch up before waking cache and context HTTP readers. While
// waiting, Git updates keep flowing and only file metadata is sampled.
type pendingUsageFile struct {
	key                       contextCacheKey
	path                      string
	baseline                  os.FileInfo
	until                     time.Time
	expectedUsed, expectedMax float64
}

func newPendingUsageFile(rec *Record) *pendingUsageFile {
	key := contextKey(rec.Info)
	p := &pendingUsageFile{key: key, path: analyticsPath(key.provider, key.external), until: time.Now().Add(sessionUsageFlushWait)}
	if key.provider == "codex" && time.Since(rec.contextReportedAt) < sessionUsageFlushWait {
		c := providerMap(rec.Info["context"])
		p.expectedUsed, p.expectedMax = N(c, "used"), N(c, "max")
	}
	if state, ok := analyticsFiles.Load(p.path); ok {
		s := state.(*analyticsState)
		s.mu.Lock()
		if p.expectedMax <= 0 || s.window != p.expectedMax || s.used != p.expectedUsed {
			p.baseline = s.file
		}
		s.mu.Unlock()
	}
	return p
}

func (p *pendingUsageFile) ready(config M) bool {
	if p.path == "" || !time.Now().Before(p.until) {
		return true
	}
	st, err := os.Stat(p.path)
	if err != nil {
		return true
	}
	if p.baseline != nil && st.Size() == p.baseline.Size() && st.ModTime().Equal(p.baseline.ModTime()) {
		return false
	}
	p.baseline = st
	if p.expectedMax <= 0 {
		return true
	}
	matched := false
	err = readAnalyticsTranscript(p.key.provider, p.path, config, func(s *analyticsState, _ int64) {
		matched = s.window == p.expectedMax && s.used == p.expectedUsed
	})
	return err != nil || matched
}

func sessionEntryDetails(e M) detailChange {
	switch S(e, "kind") {
	case "result":
		return detailGit | detailUsage
	case "system":
		if B(e, "compaction") {
			return detailUsage
		}
	case "tool":
		switch S(e, "status") {
		case "done", "completed", "error", "failed":
			switch strings.ToLower(S(e, "tool")) {
			case "filechange", "edit", "write", "multiedit", "notebookedit", "apply_patch", "command", "bash", "powershell":
				return detailGit
			}
		}
	}
	return 0
}
