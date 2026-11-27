package host

import (
	"context"
	"testing"
	"time"
)

type usageRefreshCall struct {
	provider string
	forced   bool
}

type liveUsageFixture struct {
	fakeProvider
	name    string
	calls   chan<- usageRefreshCall
	release <-chan struct{}
}

func (p *liveUsageFixture) Do(ctx context.Context, action string, rec *Record, body M) (any, error) {
	if action != "usage" {
		return p.fakeProvider.Do(ctx, action, rec, body)
	}
	p.calls <- usageRefreshCall{p.name, B(body, "force")}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-p.release:
		return M{"windows": []M{{"label": "Weekly", "usedPercent": 50}}, "at": nowMS()}, nil
	}
}

func TestUsageLiveRouteThrottlesAndCoalescesProviderReads(t *testing.T) {
	app := testApp(t)
	calls := make(chan usageRefreshCall, 12)
	release := make(chan struct{})
	defer func() {
		if release != nil {
			close(release)
		}
	}()
	initialAge := map[string]time.Duration{
		"codex":       25 * time.Second,
		"claude":      75 * time.Second,
		"antigravity": 45 * time.Second,
	}
	for name, age := range initialAge {
		app.Providers[name] = &liveUsageFixture{name: name, calls: calls, release: release}
		app.usageAt[name] = time.Now().Add(-age)
		app.usage[name] = M{"windows": []M{{"label": "Weekly", "usedPercent": 42}}, "at": nowMS() - age.Milliseconds()}
	}

	assertQueued := func(codex, claude, antigravity bool) {
		t.Helper()
		app.mu.Lock()
		defer app.mu.Unlock()
		if app.usageLoading["codex"] != codex || app.usageLoading["claude"] != claude || app.usageLoading["antigravity"] != antigravity {
			t.Fatalf("unexpected refresh queue: %v", app.usageLoading)
		}
	}
	awaitCalls := func(providers ...string) {
		t.Helper()
		expected := make(map[string]bool)
		for _, provider := range providers {
			expected[provider] = true
		}
		deadline := time.After(2 * time.Second)
		for range providers {
			select {
			case call := <-calls:
				if !expected[call.provider] || !call.forced {
					t.Fatalf("unexpected provider refresh: %+v", call)
				}
				delete(expected, call.provider)
			case <-deadline:
				t.Fatalf("provider refreshes missing: %v", expected)
			}
		}
	}
	events, cancel := app.Store.Subscribe()
	defer cancel()
	awaitEvents := func(count int) {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for range count {
			select {
			case <-events:
			case <-deadline:
				t.Fatal("missing usage event")
			}
		}
	}

	migrationAPIResponse(t, app, "/api/usage")
	assertQueued(false, false, false)
	app.mu.Lock()
	providerMap(app.usage["antigravity"])["error"] = "transient"
	app.mu.Unlock()
	snapshot := migrationAPIResponse(t, app, "/api/usage?live=1")
	windows := maps(providerMap(snapshot["codex"])["windows"])
	if len(windows) != 1 || N(windows[0], "usedPercent") != 42 {
		t.Fatalf("first live read should return the saved snapshot: %v", snapshot)
	}
	assertQueued(true, true, false)
	migrationAPIResponse(t, app, "/api/usage?live=1")
	awaitCalls("codex", "claude")
	close(release)
	release = nil
	awaitEvents(2)

	migrationAPIResponse(t, app, "/api/usage?live=1")
	assertQueued(false, false, false)
	app.mu.Lock()
	app.usageAt["antigravity"] = time.Now().Add(-95 * time.Second)
	app.mu.Unlock()
	migrationAPIResponse(t, app, "/api/usage?live=1")
	awaitCalls("antigravity")
	awaitEvents(1)

	migrationAPIResponse(t, app, "/api/usage?live=1&force=1")
	awaitCalls("codex", "claude", "antigravity")
	awaitEvents(3)
}
