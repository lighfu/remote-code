package host

import (
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"
)

func TestAnalyticsStatsOnlyMatchesCorrectedWindow(t *testing.T) {
	var series analyticsSeries
	check := func(ttl time.Duration) M {
		t.Helper()
		stats, omitted := series.project(1234, false)
		full, detail := series.result(1234)
		if omitted != nil || !reflect.DeepEqual(stats, full) {
			t.Fatalf("stats-only = %#v, detail present = %v, full stats = %#v", stats, omitted != nil, full)
		}
		if !reflect.DeepEqual(stats["cache"], detail["summary"]) || N(providerMap(stats["cache"]), "ttlMs") != float64(ttl.Milliseconds()) {
			t.Fatalf("wrong cache summary for %v: %#v", ttl, stats["cache"])
		}
		for _, field := range []string{"savedKnown", "savedPartial", "savedUsd"} {
			if detail[field] != stats[field] {
				t.Fatalf("%s differs between stats and detail: %v, %v", field, stats[field], detail[field])
			}
		}
		return detail
	}
	if recent := check(0)["recent"].([]M); recent == nil || len(recent) != 0 {
		t.Fatal("empty detail must include an empty request list")
	}

	const model = "claude-sonnet-4"
	series.add("claude", "initial", analyticsUsage{Model: model, At: 1000, Write1: 10}, nil)
	if recent := check(time.Hour)["recent"].([]M); recent[0]["gapMs"] != nil {
		t.Fatal("first request had a gap")
	}
	for i := range 200 {
		series.add("claude", strconv.Itoa(i), analyticsUsage{At: int64(i+2) * 1000, Model: model, Read: 90, Fresh: 10}, nil)
	}
	// The hourly write is now outside the recent window. A correction to
	// the oldest visible request can change the TTL without adding a row.
	check(time.Hour)
	series.add("claude", "0", analyticsUsage{Model: model, Write5: 10}, nil)
	series.add("claude", "199", analyticsUsage{Model: "unpriced", At: 999999, Read: 75, Fresh: 25}, nil)
	detail := check(codexCacheTTL)
	recent := detail["recent"].([]M)
	if len(recent) != 200 || N(recent[199], "gapMs") != 1000 || N(recent[0], "at") != 201000 ||
		N(providerMap(detail["summary"]), "lastHit") != .75 || !B(detail, "savedPartial") {
		t.Fatal("corrected samples lost their original timestamps, cache state, or partial savings")
	}
	series.add("claude", "0", analyticsUsage{Model: model, Fresh: 10}, nil)
	check(time.Hour)
}

func TestAnalyticsStatsOnlyIncludesClaudeChildren(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	id := NewID()
	dir := filepath.Join(home, "projects", "test")
	const row = `{"type":"assistant","message":{"id":"request","model":"claude-sonnet-4","usage":{"input_tokens":10}}}` + "\n"
	writeClaudeWorkflowFixture(t, dir, id+".jsonl", row)
	writeClaudeWorkflowFixture(t, filepath.Join(dir, id), "subagents/child.jsonl", row)
	a := &App{}
	rec := &Record{Info: M{"provider": "claude", "externalId": id}}
	stats, omitted, err := a.sessionAnalytics(rec, false)
	if err != nil || omitted != nil || N(providerMap(stats["tokens"]), "input") != 20 || N(stats, "bytes") != float64(2*len(row)) {
		t.Fatalf("incorrect background aggregate: %#v, %v", stats, err)
	}
	full, detail, err := a.analytics(rec)
	if err != nil || !reflect.DeepEqual(stats, full) || len(providerRows(detail["recent"])) != 1 {
		t.Fatalf("inconsistent full projection: %#v, %v", full, err)
	}
}

func TestAnalyticsSeriesSharesRepeatedStrings(t *testing.T) {
	var series analyticsSeries
	add := func(id, model, tier string) {
		series.add("codex", id, analyticsUsage{Model: strings.Clone(model), Tier: strings.Clone(tier)}, nil)
	}
	add("one", "model-a", "priority")
	add("two", "model-a", "priority")
	first, second := series.requests[0], series.requests[1]
	if unsafe.StringData(first.Model) != unsafe.StringData(second.Model) || unsafe.StringData(first.Tier) != unsafe.StringData(second.Tier) {
		t.Fatal("identical adjacent model and tier retained separate strings")
	}
	add("one", "model-b", "default")
	if first.Model != "model-b" || first.Tier != "default" || second.Model != "model-a" || second.Tier != "priority" {
		t.Fatal("a correction changed another sample's model or tier")
	}
}

func BenchmarkAnalyticsProjection(b *testing.B) {
	var series analyticsSeries
	for i := range 200 {
		series.add("claude", strconv.Itoa(i), analyticsUsage{
			Model: "claude-sonnet-4", At: int64(i+1) * 1000, Read: 900, Write5: 10, Fresh: 90, Output: 20,
		}, nil)
	}
	for _, name := range []string{"Detail", "StatsOnly"} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			withDetail := name == "Detail"
			for b.Loop() {
				series.project(1234, withDetail)
			}
		})
	}
}
