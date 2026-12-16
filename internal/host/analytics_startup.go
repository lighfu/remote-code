package host

import (
	"crypto/sha256"
	"encoding/json"
	"os"
	"slices"
	"sync"
)

const claudeAnalyticsCache = "claude-analytics"
const claudeUsageCache = "claude-usage"

// The session already stores its plan and stats. Persist only evidence that
// these projections agree with a complete scan of this exact set of logs.
type analyticsStartupProof struct {
	Plan, Stats string
	Files       []startupFileStamp
}

func analyticsFieldDigest(info M, field string, value any) string {
	data, err := json.Marshal([]any{S(info, "externalId"), S(info, "resumeAt"), field, value})
	if err != nil {
		return ""
	}
	return fileDigest(data)
}

type analyticsStartupCheck struct {
	mu          sync.Mutex
	loaded      bool
	plan, stats string
	paths       []string
	files       []os.FileInfo
}

// Check the saved hint and file boundaries once. Later polls check only
// metadata, just like an existing analytics cursor. A miss permanently
// switches this session to normal incremental reads for the current run.
func (a *App) reuseClaudeAnalytics(info M, field string) bool {
	id := S(info, "id")
	if a.DataDir == "" || id == "" || S(info, "externalId") == "" {
		return false
	}
	value, ok := a.analyticsStartup.Load(id)
	if !ok {
		value, _ = a.analyticsStartup.LoadOrStore(id, &analyticsStartupCheck{})
	}
	check := value.(*analyticsStartupCheck)
	check.mu.Lock()
	defer check.mu.Unlock()
	if !check.loaded {
		check.loaded = true
		var saved analyticsStartupProof
		if loadStartupCache(a.DataDir, claudeAnalyticsCache, id, &saved) {
			check.load(info, saved)
		}
	}
	if len(check.files) == 0 {
		return false
	}
	if check.matches(info, field) {
		return true
	}
	check.files, check.paths = nil, nil
	return false
}

func (c *analyticsStartupCheck) load(info M, saved analyticsStartupProof) {
	root := analyticsPath("claude", S(info, "externalId"))
	paths, err := claudeAnalyticsPaths(root)
	if root == "" || err != nil || len(paths) != len(saved.Files) {
		return
	}
	files := make([]os.FileInfo, len(paths))
	for i, path := range paths {
		current, err := os.Stat(path)
		if err != nil {
			return
		}
		if stamp, ok := stampStartupFile(path, current); !ok || stamp != saved.Files[i] {
			return
		}
		files[i] = current
	}
	c.paths, c.files, c.plan, c.stats = paths, files, saved.Plan, saved.Stats
}

func (c *analyticsStartupCheck) matches(info M, field string) bool {
	want := c.plan
	paths := c.paths[:1]
	if field == "stats" {
		want = c.stats
		var err error
		paths, err = claudeAnalyticsPaths(paths[0])
		if err != nil || len(paths) != len(c.paths) {
			return false
		}
	}
	if want == "" || analyticsFieldDigest(info, field, info[field]) != want {
		return false
	}
	for i, path := range paths {
		current, err := os.Stat(path)
		if err != nil || path != c.paths[i] || !sameStartupFile(current, c.files[i]) {
			return false
		}
	}
	return true
}

// Called after background tasks have stopped. Rebuild from already parsed
// files only. An unchanged warm session can keep its original proof.
func (a *App) saveAnalyticsStartup() {
	a.analyticsStartup.Range(func(key, value any) bool {
		id := key.(string)
		check := value.(*analyticsStartupCheck)
		check.mu.Lock()
		warm := len(check.files) != 0
		check.mu.Unlock()
		if !warm {
			rec := a.Store.infoRecord(id)
			if rec != nil && S(rec.Info, "provider") == "claude" {
				if proof, ok := a.claudeAnalyticsProof(rec.Info); ok {
					saveStartupCache(a.DataDir, claudeAnalyticsCache, id, proof)
				}
			}
		}
		return true
	})
}

func (a *App) claudeAnalyticsProof(info M) (analyticsStartupProof, bool) {
	var proof analyticsStartupProof
	root := analyticsPath("claude", S(info, "externalId"))
	paths, err := claudeAnalyticsPaths(root)
	if root == "" || err != nil {
		return proof, false
	}
	var stats M
	complete := true
	for i, path := range paths {
		value, ok := analyticsFiles.Load(path)
		if !ok {
			complete = false
			continue
		}
		s := value.(*analyticsState)
		s.mu.Lock()
		file := s.file
		if file == nil || file.Size() != s.offset || len(s.rest) != 0 || s.skipping || s.claudeAgent != "" {
			s.mu.Unlock()
			complete = false
			continue
		}
		var visiblePlan string
		if i == 0 {
			plan := info["plan"]
			if s.claudePlan.touched {
				plan = s.claudePlan.snapshot()
			}
			proof.Plan = analyticsFieldDigest(info, "plan", plan)
			if s.claudePlan.touched && proof.Plan == analyticsFieldDigest(info, "plan", info["plan"]) {
				visiblePlan = proof.Plan
			}
			stats, _ = s.project(s.offset, false)
		} else if stats != nil {
			mergeClaudeChildUsage(stats, s, s.offset)
		}
		cursor := s.claudeUsageCursor(visiblePlan)
		s.mu.Unlock()
		stamp, ok := stampStartupFile(path, file)
		if !ok {
			complete = false
			continue
		}
		if cursor != nil {
			cursor.Stamp = stamp
			saveStartupCache(a.DataDir, claudeUsageCache, path, cursor)
		}
		proof.Files = append(proof.Files, stamp)
	}
	if !complete {
		return proof, false
	}
	stats, _ = mergedAnalyticsStats("claude", providerMap(info["stats"]), stats)
	proof.Stats = analyticsFieldDigest(info, "stats", stats)
	return proof, true
}

// A growing file needs its own cursor even if another member of the session
// was added, replaced or removed. IDs are opaque hashes, never transcript text.
type claudeUsageCursor struct {
	Stamp             startupFileStamp
	Requests          []claudeUsageRequest
	Cost, Saved, Used float64
	BeforeAt, TTL     int64
	Expired           int
	PlanDigest        string   `json:",omitempty"`
	PlanUpdatedAt     int64    `json:",omitempty"`
	Tasks             []string `json:",omitempty"`
	ToolHashes        []byte   `json:",omitempty"`
}

type claudeUsageRequest struct {
	ID     []byte     `json:"i"`
	At     int64      `json:"a"`
	Model  string     `json:"m"`
	Tokens [5]float64 `json:"t"`
}

func claudeUsageKey(id string) string {
	sum := sha256.Sum256([]byte(id))
	return string(sum[:])
}

func (s *analyticsState) claudeUsageCursor(visiblePlan string) *claudeUsageCursor {
	// Only the visible plan can be reconstructed from session metadata. A
	// hidden task list or a pending tool input needs the original transcript.
	p := &s.claudePlan
	if p.touched && visiblePlan == "" || len(p.creating) != 0 ||
		p.useTasks && len(p.items) != 0 || !p.useTasks && len(p.tasks) != 0 ||
		s.missingCost || s.missingSavings || s.count > maxStartupCache/96 ||
		s.resumedClaude != nil && s.resumedClaude.Size == s.offset {
		return nil
	}
	h := s.cacheBeforeRecent
	c := &claudeUsageCursor{Cost: s.cost, Saved: s.saved, Used: s.used, BeforeAt: h.at, TTL: h.ttl, Expired: h.expired,
		Requests: make([]claudeUsageRequest, s.count)}
	c.PlanDigest, c.PlanUpdatedAt = visiblePlan, p.updatedAt
	c.Tasks = slices.Clone(p.taskOrder)
	c.ToolHashes = make([]byte, 0, len(p.seen)*sha256.Size)
	for key := range p.seen {
		c.ToolHashes = append(c.ToolHashes, key[:]...)
	}
	for id, u := range s.seen {
		if s.resumedClaude == nil {
			id = claudeUsageKey(id)
		}
		c.Requests[u.index] = savedClaudeRequest([]byte(id), u)
	}
	// Anonymous rows can still be restored while in the recent window.
	covered := len(s.seen)
	for _, u := range s.requests {
		if c.Requests[u.index].ID == nil {
			c.Requests[u.index] = savedClaudeRequest(nil, u)
			covered++
		}
	}
	if covered != s.count {
		return nil
	}
	for _, request := range c.Requests {
		if len(request.Model) > 128 {
			return nil
		}
	}
	return c
}

func savedClaudeRequest(key []byte, u *analyticsSample) claudeUsageRequest {
	return claudeUsageRequest{key, u.At, u.Model, [5]float64{u.Read, u.Write5, u.Write1, u.Fresh, u.Output}}
}

func (c *claudeUsageCursor) restorePlan(info M, p *claudePlanState) bool {
	if len(c.ToolHashes)%sha256.Size != 0 {
		return false
	}
	if len(c.ToolHashes) != 0 {
		p.seen = make(map[[sha256.Size]byte]bool, len(c.ToolHashes)/sha256.Size)
		for i := 0; i < len(c.ToolHashes); i += sha256.Size {
			p.seen[[sha256.Size]byte(c.ToolHashes[i:])] = true
		}
	}
	if c.PlanDigest == "" {
		return len(c.Tasks) == 0
	}
	if info == nil || analyticsFieldDigest(info, "plan", info["plan"]) != c.PlanDigest {
		return false
	}
	p.touched, p.updatedAt = true, c.PlanUpdatedAt
	p.replaceItems(providerMap(info["plan"])["items"])
	if len(c.Tasks) != 0 {
		if len(c.Tasks) != len(p.items) {
			return false
		}
		p.tasks = make(map[string]claudePlanItem, len(c.Tasks))
		for i, id := range c.Tasks {
			p.tasks[id] = p.items[i]
		}
		p.items, p.taskOrder, p.useTasks = nil, c.Tasks, true
	}
	return analyticsFieldDigest(info, "plan", p.snapshot()) == c.PlanDigest
}

func (a *App) restoreClaudeAnalytics(path string, session M) {
	if path == "" || a.DataDir == "" {
		return
	}
	if _, ok := analyticsFiles.Load(path); ok {
		return
	}
	var c claudeUsageCursor
	if !loadStartupCache(a.DataDir, claudeUsageCache, path, &c) {
		return
	}
	info, err := os.Stat(path)
	if err != nil || !matchStartupPrefix(path, info, c.Stamp) {
		return
	}
	s := &analyticsState{}
	if !c.restorePlan(session, &s.claudePlan) {
		return
	}
	for _, request := range c.Requests {
		if len(request.ID) != 0 && len(request.ID) != sha256.Size {
			return
		}
		t := request.Tokens
		s.add("claude", string(request.ID), analyticsUsage{At: request.At, Model: request.Model,
			Read: t[0], Write5: t[1], Write1: t[2], Fresh: t[3], Output: t[4]}, nil)
	}
	if s.count != len(c.Requests) {
		return
	}
	// Preserve rounding and history from before any late usage corrections.
	s.cost, s.saved, s.used = c.Cost, c.Saved, c.Used
	s.cacheBeforeRecent = analyticsCacheHistory{at: c.BeforeAt, ttl: c.TTL, expired: c.Expired}
	stamp := c.Stamp
	s.file, s.offset, s.resumedClaude = info, stamp.Size, &stamp
	analyticsFiles.LoadOrStore(path, s)
}
