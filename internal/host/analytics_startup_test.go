package host

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func startupUsageRow(id string, n int) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":"2026-01-01T00:00:00Z","message":{"id":"private-%s","model":"claude-sonnet-4","usage":{"input_tokens":%d,"output_tokens":3},"content":[{"type":"text","text":"private-message"}]}}`+"\n", id, n)
}

func startupUsageFixture(t *testing.T, transcript string) (app *App, id, root, child string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	external := NewID()
	dir := filepath.Join(home, "projects", "startup")
	root = filepath.Join(dir, external+".jsonl")
	child = filepath.Join(dir, external, "subagents", "child.jsonl")
	writeClaudeWorkflowFixture(t, dir, external+".jsonl", transcript)
	writeClaudeWorkflowFixture(t, filepath.Join(dir, external), "subagents/child.jsonl", startupUsageRow("child", 3))
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = store.Close()
		analyticsFiles.Delete(root)
		analyticsFiles.Delete(child)
		analyticsPaths.Delete("claude:" + external)
	})
	app = &App{DataDir: t.TempDir(), Store: store}
	rec := store.Create(M{"provider": "claude", "externalId": external})
	id = S(rec.Info, "id")
	app.refreshClaudePlan(rec)
	app.readSessionAnalytics(rec)
	app.saveAnalyticsStartup()
	analyticsFiles.Delete(root)
	analyticsFiles.Delete(child)
	return &App{DataDir: app.DataDir, Store: store}, id, root, child
}

func TestClaudeAnalyticsStartupSkipsUnchangedPolls(t *testing.T) {
	const plan = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"private-tool","name":"TodoWrite","input":{"todos":[{"content":"private-plan","status":"pending"}]}}]}}` + "\n"
	a, id, root, child := startupUsageFixture(t, startupUsageRow("parent", 2)+plan)
	rec := a.Store.infoRecord(id)
	if rec.Info["plan"] == nil || N(providerMap(providerMap(rec.Info["stats"])["tokens"]), "input") != 5 {
		t.Fatal("missing initial plan or child usage")
	}
	for _, path := range []string{startupCachePath(a.DataDir, claudeAnalyticsCache, id), startupCachePath(a.DataDir, claudeUsageCache, child), startupCachePath(a.DataDir, claudeUsageCache, root)} {
		data, err := os.ReadFile(path)
		if err != nil || bytes.Contains(data, []byte("private-")) {
			t.Fatalf("missing cache or persisted transcript text: %v", err)
		}
	}
	a.refreshClaudePlan(rec)
	// Subsequent polls must not read the cache again or rewrite it on close.
	path := startupCachePath(a.DataDir, claudeAnalyticsCache, id)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	a.refreshClaudePlan(rec)
	a.readSessionAnalytics(rec)
	a.saveAnalyticsStartup()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("unchanged startup proof rewritten")
	}
	for _, path := range []string{root, child} {
		if _, ok := analyticsFiles.Load(path); ok {
			t.Fatal("background refresh reparsed an unchanged transcript")
		}
	}
	_, detail, err := a.analytics(rec)
	if err != nil || len(providerRows(detail["recent"])) != 1 {
		t.Fatalf("explicit detail unavailable: %v", err)
	}
}

func TestClaudeAnalyticsStartupResumesPlanUpdates(t *testing.T) {
	const todo = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"private-list","name":"TodoWrite","input":{"todos":[{"content":"private-item","activeForm":"private-active","status":"in_progress"}]}}]}}` + "\n"
	const advance = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"private-advance","name":"mcp__ccd_turn__update_plan","input":{"advance":true}}]}}` + "\n"
	const create = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"private-create","name":"TaskCreate","input":{"subject":"private-item","activeForm":"private-active"}}]}}` + "\n"
	const result = `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"private-create","content":"Task #37 created"}]}}` + "\n"
	const update = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"private-update","name":"TaskUpdate","input":{"taskId":"37","status":"completed"}}]}}` + "\n"
	for _, tc := range []struct {
		name, before, after string
		changedPlan         bool
	}{
		{"items", todo, advance + todo, false},
		{"tasks", create + result, update + create + result, false},
		{"stale", todo, advance, true},
		{"pending", create, result + update, false},
		{"hidden", todo + create + result, update, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, id, root, _ := startupUsageFixture(t, startupUsageRow("first", 4)+tc.before)
			rec := a.Store.infoRecord(id)
			if tc.changedPlan {
				rec.Info["plan"] = nil
			}
			f, err := os.OpenFile(root, os.O_WRONLY|os.O_APPEND, 0600)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.WriteString(tc.after)
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			a.refreshClaudePlan(rec)
			items := providerRows(providerMap(rec.Info["plan"])["items"])
			if len(items) != 1 || S(items[0], "content") != "private-item" || S(items[0], "status") != "completed" || S(items[0], "activeForm") != "private-active" {
				t.Fatalf("incorrect plan after offline edit: %v", items)
			}
			value, ok := analyticsFiles.Load(root)
			wantResume := tc.name == "items" || tc.name == "tasks"
			if !ok || (value.(*analyticsState).resumedClaude != nil) != wantResume {
				t.Fatalf("expected incremental resume = %t", wantResume)
			}
		})
	}
}

func TestClaudeAnalyticsStartupResumesAndCorrects(t *testing.T) {
	var input strings.Builder
	for i := range 230 {
		input.WriteString(startupUsageRow(fmt.Sprint(i), 4))
	}
	input.WriteString(strings.Replace(startupUsageRow("anonymous", 7), `"id":"private-anonymous",`, "", 1))
	a, id, root, child := startupUsageFixture(t, input.String())
	for i := range 2 {
		before := map[string]int64{}
		for path, add := range map[string]string{
			root:  startupUsageRow("0", 30+i) + startupUsageRow(fmt.Sprint(230+i), 5),
			child: startupUsageRow("child", 8+i),
		} {
			prev, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			before[path] = prev.Size()
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.WriteString(add)
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
		}
		rec := a.Store.infoRecord(id)
		a.refreshClaudePlan(rec)
		a.readSessionAnalytics(rec)
		stats, detail, err := a.analytics(rec)
		if err != nil {
			t.Fatal(err)
		}
		for path, size := range before {
			value, ok := analyticsFiles.Load(path)
			if !ok || value.(*analyticsState).resumedClaude == nil || value.(*analyticsState).resumedClaude.Size != size {
				t.Fatalf("did not resume from the prior %d-byte prefix", size)
			}
		}
		a.saveAnalyticsStartup()
		analyticsFiles.Delete(root)
		analyticsFiles.Delete(child)
		cold, history, err := (&App{}).analytics(rec)
		if err != nil || !reflect.DeepEqual(cold, stats) || !reflect.DeepEqual(history, detail) {
			t.Fatalf("resumed usage disagrees with replay: %v, %v vs %v", err, stats, cold)
		}
		analyticsFiles.Delete(root)
		analyticsFiles.Delete(child)
		a = &App{DataDir: a.DataDir, Store: a.Store}
	}
}

func TestClaudeAnalyticsStartupRefusesIncompleteRows(t *testing.T) {
	a, id, root, _ := startupUsageFixture(t, startupUsageRow("first", 2)+`{"type":"assistant"`)
	for _, path := range []string{startupCachePath(a.DataDir, claudeAnalyticsCache, id), startupCachePath(a.DataDir, claudeUsageCache, root)} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("incomplete transcript produced a startup hint: %v", err)
		}
	}
}

func TestClaudeAnalyticsStartupInvalidation(t *testing.T) {
	for _, test := range []string{"plan", "stats", "resumeAt", "replace", "add", "remove"} {
		t.Run(test, func(t *testing.T) {
			a, id, root, child := startupUsageFixture(t, startupUsageRow("parent", 2))
			rec := a.Store.infoRecord(id)
			if !a.reuseClaudeAnalytics(rec.Info, "plan") {
				t.Fatal("expected unchanged startup plan")
			}
			field := "stats"
			switch test {
			case "plan", "stats", "resumeAt":
				rec.Info[test] = "different"
				if test == "plan" {
					field = "plan"
				}
			case "replace":
				if err := os.WriteFile(child, []byte(startupUsageRow("child", 7)), 0600); err != nil {
					t.Fatal(err)
				}
				a = &App{DataDir: a.DataDir, Store: a.Store}
			case "add":
				newPath := filepath.Join(filepath.Dir(child), "added.jsonl")
				if err := os.WriteFile(newPath, []byte(startupUsageRow("added", 1)), 0600); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { analyticsFiles.Delete(newPath) })
			case "remove":
				if err := os.Remove(child); err != nil {
					t.Fatal(err)
				}
			}
			if a.reuseClaudeAnalytics(rec.Info, field) {
				t.Fatal("stale startup projection accepted")
			}
			if test == "replace" || test == "add" || test == "remove" {
				a.readSessionAnalytics(rec)
				got := N(providerMap(providerMap(a.Store.infoRecord(id).Info["stats"])["tokens"]), "input")
				if got != map[string]float64{"replace": 9, "add": 6, "remove": 2}[test] {
					t.Fatalf("incorrect child aggregate: %v", got)
				}
				if value, ok := analyticsFiles.Load(root); !ok || value.(*analyticsState).resumedClaude == nil {
					t.Fatal("child change discarded the unchanged parent's cursor")
				}
			}
		})
	}
}
