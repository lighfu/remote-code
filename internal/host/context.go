package host

import (
	"cmp"
	"context"
	"errors"
	"math"
	"sort"
	"time"
)

type contextCategoryLabel struct{ id, name string }

func contextCategory(label contextCategoryLabel, tokens any, kind string) M {
	return M{"id": label.id, "name": label.name, "tokens": tokens, "kind": kind, "color": ""}
}

func conversationContext(tokens any) M {
	return contextCategory(contextCategoryLabel{"messages", "Conversation"}, tokens, "estimated")
}

func appendWeightedContext(categories []M, labels []contextCategoryLabel, weights []int64, tokens float64) []M {
	var total int64
	for _, weight := range weights {
		total += weight
	}
	if total == 0 {
		return categories
	}
	var weightSoFar, tokensSoFar int64
	for i, weight := range weights {
		if weight == 0 {
			continue
		}
		weightSoFar += weight
		// Round cumulative shares so the rows add up to the measured usage.
		next := int64(math.Round(tokens * float64(weightSoFar) / float64(total)))
		categories = append(categories, contextCategory(labels[i], next-tokensSoFar, "estimated"))
		tokensSoFar = next
	}
	return categories
}

func estimatedContext[T int64 | float64](model any, used, window float64, available T, categories []M) M {
	if len(categories) == 0 {
		categories = []M{conversationContext(T(used))}
	}
	percentage := 0.0
	if window > 0 {
		percentage = 100 * used / window
		categories = append(categories, contextCategory(contextCategoryLabel{"free_space", "Available"}, available, "free"))
	}
	return M{"model": model, "totalTokens": T(used), "maxTokens": T(window), "percentage": percentage, "estimated": true, "categories": categories}
}

func estimatedContextDetails(detail M) M {
	fillContextDetails(detail)
	return detail
}

func fillContextDetails(c M) {
	for _, key := range []string{"categories", "mcpServers", "memoryFiles", "skills", "agents"} {
		if c[key] == nil {
			c[key] = []M{}
		}
	}
	if _, ok := c["messages"]; !ok {
		c["messages"] = nil
	}
	c["isAutoCompactEnabled"] = B(c, "isAutoCompactEnabled")
}

func normalizeContext(v any) M {
	c := clone(providerMap(v))
	if len(c) == 0 {
		return c
	}
	c["model"] = S(c, "model")
	fillContextDetails(c)
	if _, ok := c["autoCompactThreshold"]; !ok {
		c["autoCompactThreshold"] = nil
	}
	type serverUsage struct{ tokens, tools float64 }
	servers := map[string]serverUsage{}
	for _, tool := range maps(c["mcpTools"]) {
		name := S(tool, "serverName")
		s := servers[name]
		s.tokens += N(tool, "tokens")
		s.tools++
		servers[name] = s
	}
	if len(servers) > 0 {
		rows := make([]M, 0, len(servers))
		for name, s := range servers {
			rows = append(rows, M{"name": name, "tokens": s.tokens, "tools": s.tools})
		}
		sort.Slice(rows, func(i, j int) bool { return N(rows[i], "tokens") > N(rows[j], "tokens") })
		c["mcpServers"] = rows
	}
	if skills, ok := c["skills"].(map[string]any); ok {
		c["skills"] = maps(skills["skillFrontmatter"])
	}
	for _, agent := range maps(c["agents"]) {
		agent["name"] = cmp.Or(S(agent, "name"), S(agent, "agentType"))
	}
	if mb, ok := c["messageBreakdown"].(map[string]any); ok {
		tools := []M{}
		for _, t := range maps(mb["toolCallsByType"]) {
			tools = append(tools, M{"name": S(t, "name"), "tokens": N(t, "callTokens") + N(t, "resultTokens")})
		}
		c["messages"] = M{"toolCalls": N(mb, "toolCallTokens"), "toolResults": N(mb, "toolResultTokens"), "attachments": N(mb, "attachmentTokens"), "assistant": N(mb, "assistantMessageTokens"), "user": N(mb, "userMessageTokens"), "byTool": tools}
	}
	return c
}
func (a *App) contextSnapshot(ctx context.Context, rec *Record, cached bool) (M, error) {
	if usesClaudeAgentTranscript(rec.Info) {
		// Agent transcript analytics already keeps an incremental file cursor.
		// Read it directly so a manual refresh includes requests just written by Claude.
		detail, err := a.do(ctx, "contextDetail", rec, M{})
		return normalizeContext(detail), err
	}
	return a.loadContextSnapshot(ctx, rec, cached, func(ctx context.Context) (any, error) {
		switch S(rec.Info, "provider") {
		case "codex", "antigravity":
			return providerEstimatedContext(rec, a.Config.Raw)
		default:
			return a.do(ctx, "contextDetail", rec, M{"cached": false})
		}
	})
}

func providerEstimatedContext(rec *Record, config M) (detail M, err error) {
	provider := S(rec.Info, "provider")
	if readErr := readAnalyticsTranscript(provider, analyticsPath(provider, analyticsSessionID(rec.Info)), config, func(s *analyticsState, _ int64) {
		detail, err = s.estimateContext(rec, provider)
	}); readErr != nil {
		return (&analyticsState{}).estimateContext(rec, provider)
	}
	return detail, err
}

func (s *analyticsState) estimateContext(rec *Record, provider string) (M, error) {
	current := providerMap(rec.Info["context"])
	used, window := s.used, s.window
	model := S(rec.Info, "model")
	if provider == "antigravity" {
		used, window = N(current, "used"), N(current, "max")
		if used <= 0 {
			used = s.used
		}
		if window <= 0 && s.used > 0 {
			window = agyDefaultContextWindow
		}
		if agyModelUnset(model) {
			model = s.agyContext.model
		}
	} else {
		// The socket can report a new measurement before it appears in the rollout.
		if window <= 0 || time.Since(rec.contextReportedAt) < sessionUsageFlushWait {
			used, window = N(current, "used"), N(current, "max")
		}
		model = cmp.Or(model, s.model)
	}
	if window <= 0 {
		return nil, errors.New("Context size is not known yet")
	}
	var categories []M
	if provider == "antigravity" {
		categories = s.agyContext.categories(int64(used), s.used)
	} else if used > 0 {
		categories = appendWeightedContext(nil, codexContextLabels[:], s.codexContext.weights[:], used)
	}
	return estimatedContext(model, used, window, int64(max(0, window-used)), categories), nil
}

func (a *App) refreshLiveContext(ctx context.Context, rec *Record) {
	if p, ok := a.Providers[S(rec.Info, "provider")].(*nativeProvider); ok && p.name == "claude" {
		// Following a PC transcript marks it live even when no control channel is attached.
		if session := p.session(S(rec.Info, "id")); session != nil {
			_, _ = a.loadContextSnapshot(ctx, rec, false, func(ctx context.Context) (any, error) {
				return session.Wire().claudeContextUsage(ctx)
			})
		}
		return
	}
	_, _ = a.contextSnapshot(ctx, rec, false)
}

type contextCacheKey struct {
	id, provider, external, resume string
}

func contextKey(info M) contextCacheKey {
	return contextCacheKey{S(info, "id"), S(info, "provider"), S(info, "externalId"), S(info, "resumeAt")}
}

type contextCacheValue struct {
	key        contextCacheKey
	at         time.Time
	reportedAt time.Time
	detail     M
}

func providerContextSummary(used, window float64) M {
	return M{"used": used, "max": window, "percent": math.Round(100 * used / window)}
}

func (r *Record) measureContext(used, window float64) bool {
	current := providerMap(r.Info["context"])
	if N(current, "used") == used && N(current, "max") == window {
		return false
	}
	now := time.Now()
	if !now.After(r.contextReportedAt) {
		now = r.contextReportedAt.Add(time.Nanosecond)
	}
	r.contextReportedAt = now
	return true
}

type contextFlight struct {
	done       chan struct{}
	detail     M
	err        error
	reportedAt time.Time
}

func (a *App) invalidateSessionContext(key contextCacheKey) {
	a.contextMu.Lock()
	defer a.contextMu.Unlock()
	if a.contexts[key.id].key == key {
		delete(a.contexts, key.id)
	}
	delete(a.contextFlights, key)
}

func (a *App) loadContextSnapshot(ctx context.Context, rec *Record, cached bool, load func(context.Context) (any, error)) (_ M, err error) {
	key := contextKey(rec.Info)
	a.contextMu.Lock()
	entry := a.contexts[key.id]
	flight := a.contextFlights[key]
	if flight != nil && rec.contextReportedAt.After(flight.reportedAt) {
		delete(a.contextFlights, key)
		flight = nil
	}
	if entry.key == key && entry.detail != nil && !rec.contextReportedAt.After(entry.reportedAt) && (cached || time.Since(entry.at) < 10*time.Second) {
		a.contextMu.Unlock()
		previous := snapshotMap(entry.detail)
		previous["cachedAt"] = entry.at.UnixMilli()
		if cached && time.Since(entry.at) > 30*time.Second && flight == nil {
			a.startTask(func() { _, _ = a.loadContextSnapshot(a.taskCtx, rec, false, load) })
		}
		return previous, nil
	}
	if flight != nil {
		a.contextMu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-flight.done:
			return snapshotMap(flight.detail), flight.err
		}
	}
	flight = &contextFlight{done: make(chan struct{}), reportedAt: rec.contextReportedAt}
	a.contextFlights[key] = flight
	a.contextMu.Unlock()
	defer func() {
		a.contextMu.Lock()
		flight.err = err
		if a.contextFlights[key] == flight {
			delete(a.contextFlights, key)
		}
		close(flight.done)
		a.contextMu.Unlock()
	}()
	timeout := 10 * time.Second
	if S(rec.Info, "provider") == "claude" {
		timeout = 30 * time.Second
	}
	check, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	value, err := load(check)
	if err != nil {
		return nil, err
	}
	c := normalizeContext(value)
	entry = contextCacheValue{key: key, at: time.Now(), reportedAt: flight.reportedAt, detail: snapshotMap(c)}
	if !a.applyContextSnapshot(entry, flight) {
		return nil, errors.New("Conversation changed while reading context")
	}
	flight.detail = entry.detail
	return c, nil
}

func (a *App) applyContextSnapshot(entry contextCacheValue, flight *contextFlight) bool {
	s := a.Store
	key, detail := entry.key, entry.detail
	// A save or timeline update may hold the store lock. Other sessions can
	// still read their cached context while we wait to commit this result.
	return editStoredRecord(s, key.id, false, func(rec *Record) bool {
		if s.closed || contextKey(rec.Info) != key {
			return false
		}
		a.contextMu.Lock()
		defer a.contextMu.Unlock()
		if a.contextFlights[key] != flight || rec.contextReportedAt.After(flight.reportedAt) {
			// A live event superseded this read. Only its original callers can see it.
			return true
		}
		if max := N(detail, "maxTokens"); max > 0 {
			ctx := M{"used": N(detail, "totalTokens"), "max": max, "percent": math.Round(N(detail, "percentage"))}
			previous := providerMap(rec.Info["context"])
			if len(previous) != len(ctx) || N(previous, "used") != N(ctx, "used") || N(previous, "max") != max || N(previous, "percent") != N(ctx, "percent") {
				rec.Info["context"] = ctx
				s.publishSessionLocked(key.id, rec.Info)
			}
		}
		a.contexts[key.id] = entry
		return true
	})
}
