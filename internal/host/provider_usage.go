package host

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

func (p *nativeProvider) rememberUsage(u M) {
	p.cacheUsage(u)
	if p.usageObserved != nil {
		p.usageObserved(u)
	} else {
		p.store.Emit(M{"type": "usage", "provider": p.name, "usage": u})
	}
}

func (p *nativeProvider) cacheUsage(u M) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if N(p.usage, "at") > N(u, "at") {
		return
	}
	p.usage = u
	p.usageUntil = time.Now().Add(providerUsageInterval(p.name, u))
}

func providerUsageInterval(name string, usage M) time.Duration {
	if S(usage, "error") != "" {
		return 30 * time.Second
	}
	if name == "codex" {
		return 2 * time.Minute
	}
	return 5 * time.Minute
}

func emptyUsage() M { return M{"windows": []M{}, "at": nowMS()} }

func (p *nativeProvider) readUsage(ctx context.Context, force bool) (any, error) {
	p.usageMu.Lock()
	defer p.usageMu.Unlock()
	p.mu.Lock()
	cached := p.usage
	valid := time.Now().Before(p.usageUntil)
	p.mu.Unlock()
	if !force && cached != nil && valid {
		return cached, nil
	}
	var result M
	var err error
	switch p.name {
	case "claude":
		result, err = p.fetchClaudeUsage(ctx)
		if err != nil || len(providerRows(result["windows"])) == 0 {
			fallback, fallbackErr := p.nativeClaudeUsage(ctx)
			if fallbackErr == nil && len(providerRows(fallback["windows"])) > 0 {
				if tickets := result["tickets"]; tickets != nil || cached != nil {
					fallback["tickets"] = cmp.Or(tickets, cached["tickets"])
				}
				result = fallback
				err = nil
			} else if fallbackErr != nil {
				err = fallbackErr
			}
		}
	case "codex":
		var raw M
		raw, err = p.requestRPC(ctx, "account/rateLimits/read", M{})
		if err == nil {
			result = p.codexUsage(raw)
		}
	case "antigravity":
		var bin string
		bin, err = FindProviderExecutable(p.name)
		if err == nil {
			c, cancel := context.WithTimeout(ctx, 90*time.Second)
			defer cancel()
			cmd := HostCommand(c, bin, "-p", "/usage", "--print-timeout", "60s")
			cmd.Dir = os.TempDir()
			var out []byte
			out, err = cmd.Output()
			if err == nil {
				result = parseAgyUsage(string(out))
			}
		}
	}
	if err == nil && S(result, "error") != "" {
		err = errors.New(S(result, "error"))
	}
	if err != nil {
		if cached == nil {
			result = emptyUsage()
		} else {
			result = clone(cached)
		}
		result["error"] = err.Error()
	}
	p.cacheUsage(result)
	return result, nil
}
func (p *nativeProvider) nativeClaudeUsage(ctx context.Context) (M, error) {
	p.mu.Lock()
	var wire *providerWire
	for _, runtime := range p.sessions {
		if w := runtime.Wire(); w.running() {
			wire = w
			break
		}
	}
	p.mu.Unlock()
	if wire != nil {
		if result, err := claudeUsageFromWire(ctx, wire); err == nil {
			return result, nil
		}
	}
	return p.probeClaude(ctx, "", true)
}

func claudeUsageFromWire(ctx context.Context, wire *providerWire) (M, error) {
	raw, err := wire.request(ctx, "get_usage", M{"skip_behaviors": true})
	if err != nil {
		return nil, err
	}
	result := parseClaudeUsage(raw)
	if len(providerRows(result["windows"])) == 0 {
		return nil, errors.New("Claude Code returned no subscription usage windows")
	}
	return result, nil
}
func providerResetTime(value any) any {
	switch n := value.(type) {
	case float64:
		if n <= 0 {
			return nil
		}
	case string:
		value = strings.TrimSpace(n)
	}
	if stamp, ok := parseProviderTimestamp(value); ok {
		return stamp
	}
	return nil
}

var claudeFiveHourLabels = M{"label": "5h", "labelKey": "hours", "labelCount": 5}

var claudeLegacyUsageWindows = []struct {
	key    string
	labels M
}{
	{"five_hour", claudeFiveHourLabels},
	{"seven_day", M{"scopeKey": "all_models"}},
	{"seven_day_opus", M{"scope": "Opus"}},
	{"seven_day_sonnet", M{"scope": "Sonnet"}},
	{"seven_day_oauth_apps", M{"scopeKey": "oauth_apps"}},
}

func (p *nativeProvider) fetchClaudeUsage(ctx context.Context) (M, error) {
	token, err := providerClaudeToken()
	if errors.Is(err, errClaudeCredentialDecode) {
		return nil, errors.New("Failed to read Claude Code credentials")
	}
	if err != nil {
		return nil, err
	}
	version := "2.1.322"
	if bin, e := FindProviderExecutable("claude"); e == nil {
		c, cancel := context.WithTimeout(ctx, 5*time.Second)
		out, _ := HostCommand(c, bin, "--version").Output()
		cancel()
		parts := strings.Fields(string(out))
		if len(parts) > 0 {
			version = parts[0]
		}
	}
	c, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(c, "GET", "https://api.anthropic.com/api/oauth/usage?at_wall=1&skip_spend=1", nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("anthropic-beta", "oauth-2025-04-20")
	request.Header.Set("anthropic-version", "2023-06-01")
	request.Header.Set("User-Agent", "claude-cli/"+version+" (external, cli)")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return nil, fmt.Errorf("Claude usage API returned HTTP %d", response.StatusCode)
	}
	var payload M
	if err = json.NewDecoder(io.LimitReader(response.Body, 4*1024*1024)).Decode(&payload); err != nil {
		return nil, err
	}
	return parseClaudeUsage(payload), nil
}
func parseClaudeUsage(payload M) M {
	rates := firstProviderMap(payload["rate_limits"], payload)
	windows := []M{}
	for _, row := range providerRows(rates["limits"]) {
		percent, known := row["percent"].(float64)
		if !known || percent < 0 || percent > 100 {
			continue
		}
		scope := providerMap(row["scope"])
		name := cmp.Or(S(providerMap(scope["model"]), "display_name"), S(providerMap(scope["surface"]), "display_name"))
		window := M{"label": "Weekly", "usedPercent": percent, "resetsAt": providerResetTime(row["resets_at"])}
		kind := S(row, "kind")
		group := S(row, "group")
		switch {
		case kind == "session" || group == "session":
			providerMerge(window, claudeFiveHourLabels)
		case kind == "weekly_all":
			window["labelKey"] = "week"
			window["scopeKey"] = "all_models"
		case kind == "weekly_scoped" || group == "weekly":
			window["labelKey"] = "week"
			if name == "" {
				window["scopeKey"] = "by_model"
			}
		default:
			if S(row, "label") == "" && name == "" {
				continue
			}
			window["label"] = S(row, "label")
		}
		if name != "" {
			window["scope"] = name
			window["label"] = S(window, "label") + " (" + name + ")"
		}
		windows = append(windows, window)
	}
	if len(windows) == 0 {
		for _, legacy := range claudeLegacyUsageWindows {
			row := providerMap(rates[legacy.key])
			percent, ok := row["utilization"].(float64)
			if !ok || percent < 0 || percent > 100 {
				continue
			}
			window := M{"label": "Weekly", "labelKey": "week", "usedPercent": percent, "resetsAt": providerResetTime(row["resets_at"])}
			providerMerge(window, legacy.labels)
			windows = append(windows, window)
		}
		for _, row := range providerRows(rates["model_scoped"]) {
			if percent, ok := row["utilization"].(float64); ok {
				windows = append(windows, M{"label": "Weekly (" + S(row, "display_name") + ")", "labelKey": "week", "scope": S(row, "display_name"), "usedPercent": percent, "resetsAt": providerResetTime(row["resets_at"])})
			}
		}
	}
	items := []M{}
	ce := providerMap(payload["cedar_ember"])
	if B(ce, "eligible") {
		for _, grant := range providerRows(ce["grants"]) {
			if B(grant, "paused") {
				continue
			}
			count := N(grant, "resets_left")
			if value, ok := grant["resets_left"].(string); ok {
				count, _ = strconv.ParseFloat(value, 64)
			}
			key := "weekly_model"
			title := "Reset ticket (Per-model weekly limit)"
			if clears, _ := grant["clears"].([]any); slices.Contains(clears, "seven_day") {
				key = "weekly_all"
				title = "Reset ticket (Weekly limit · All models)"
			}
			expiresAt := providerResetTime(grant["ends_at"])
			for range int(min(1000, count)) {
				items = append(items, M{"title": title, "titleKey": key, "expiresAt": expiresAt})
			}
		}
	}
	jt := providerMap(payload["juniper_tide"])
	if B(jt, "eligible") && B(jt, "available") {
		items = append(items, M{"title": "5-hour limit reset (once a week)", "titleKey": "session_weekly", "expiresAt": nil})
	}
	result := M{"windows": windows, "tickets": nil, "plan": payload["subscription_type"], "at": nowMS()}
	if len(items) > 0 {
		result["tickets"] = M{"available": len(items), "items": items}
	}
	if len(windows) > 0 {
		result["note"] = "Using subscription"
		result["noteKey"] = "subscription"
	} else {
		result["error"] = "Failed to read usage stats"
	}
	return result
}
func (p *nativeProvider) codexUsage(raw M) M {
	snap := firstProviderMap(raw["rateLimits"], providerMap(raw["rateLimitsByLimitId"])["codex"], raw)
	windows := []M{}
	for _, key := range []string{"primary", "secondary"} {
		window := providerMap(snap[key])
		if len(window) == 0 {
			continue
		}
		mins := N(window, "windowDurationMins")
		labelKey := "short_term"
		label := "Short-term"
		if key == "secondary" {
			labelKey = "long_term"
			label = "Long-term"
		}
		row := M{"usedPercent": N(window, "usedPercent"), "resetsAt": providerResetTime(window["resetsAt"])}
		if mins >= 10020 {
			labelKey = "week"
			label = "Weekly"
		} else if mins >= 1440 {
			labelKey = "days"
			row["labelCount"] = int(mins/1440 + 0.5)
			label = fmt.Sprintf("%.0fd", mins/1440)
		} else if mins > 0 {
			labelKey = "hours"
			row["labelCount"] = int(mins/60 + 0.5)
			label = fmt.Sprintf("%.0fh", mins/60)
		}
		row["label"] = label
		row["labelKey"] = labelKey
		windows = append(windows, row)
	}
	p.mu.Lock()
	previous := p.usage
	p.mu.Unlock()
	result := M{"windows": windows, "credits": snap["credits"], "tickets": nil, "plan": snap["planType"], "at": nowMS()}
	fillCodexUsageDetails(result, previous)
	summary := providerMap(raw["rateLimitResetCredits"])
	count, known := summary["availableCount"].(float64)
	if text, ok := summary["availableCount"].(string); ok {
		if n, e := strconv.ParseFloat(text, 64); e == nil {
			count = n
			known = true
		}
	}
	if known && count >= 0 {
		items := []M{}
		for _, credit := range providerRows(summary["credits"]) {
			if S(credit, "status") != "available" {
				continue
			}
			row := M{"title": S(credit, "title"), "expiresAt": providerResetTime(credit["expiresAt"])}
			if S(row, "title") == "" {
				row["title"] = "Reset quota"
				row["titleKey"] = "reset_limit"
			}
			items = append(items, row)
		}
		result["tickets"] = M{"available": count, "items": items}
	}
	return result
}

func fillCodexUsageDetails(next, previous M) {
	for _, key := range []string{"credits", "tickets", "plan"} {
		if next[key] == nil && previous[key] != nil {
			next[key] = previous[key]
		}
	}
}
