package host

import (
	"bufio"
	"bytes"
	"cmp"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed prices.json
var analyticsPricesJSON []byte
var analyticsPrices M

const codexCacheTTL = 5 * time.Minute

func init() { _ = json.Unmarshal(analyticsPricesJSON, &analyticsPrices) }

// A missing or malformed amount is different from an explicitly reported zero.
func reportedAmount(m M, key string) (float64, bool) {
	var amount float64
	switch value := m[key].(type) {
	case float64, int, int64:
		amount = N(m, key)
	case json.Number:
		var err error
		if amount, err = value.Float64(); err != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	return amount, amount >= 0 && !math.IsInf(amount, 0) && !math.IsNaN(amount)
}

type analyticsUsage struct {
	At                                  int64
	Model, Tier                         string
	Read, Write5, Write1, Fresh, Output float64
	CodexWrite12h                       float64 // included in Write5, the legacy Codex write-total field
}

func (u analyticsUsage) inputTokens() float64 { return u.Fresh + u.Read + u.Write5 + u.Write1 }

type analyticsSample struct {
	analyticsUsage
	index int
}

func (s *analyticsSample) value() analyticsUsage {
	if s == nil {
		return analyticsUsage{}
	}
	return s.analyticsUsage
}

type analyticsSeries struct {
	requests                                           []*analyticsSample
	seen                                               map[string]*analyticsSample
	count                                              int
	input, cached, write5, write1, output, cost, saved float64
	pricedRequests, savingsSamples                     int
	missingCost, missingSavings                        bool
	last                                               *analyticsSample
	cacheBeforeRecent                                  analyticsCacheHistory
	heatmap                                            cacheHeatmap
	provider                                           string
}

type analyticsCacheHistory struct {
	at, ttl int64
	expired int
}

func (h *analyticsCacheHistory) observe(provider string, u analyticsUsage) {
	if h.ttl == 0 {
		h.ttl = codexCacheTTL.Milliseconds()
	}
	if h.at > 0 {
		miss := u.Read < u.inputTokens()*0.5
		if provider == "claude" {
			miss = u.Read == 0 && u.Write5+u.Write1 > 0
		}
		if u.At-h.at > h.ttl && miss {
			h.expired++
		}
	}
	if u.Write1 > 0 {
		h.ttl = time.Hour.Milliseconds()
	} else if u.Write5 > 0 {
		h.ttl = codexCacheTTL.Milliseconds()
	}
	h.at = u.At
}

type analyticsState struct {
	mu sync.Mutex
	analyticsTranscript
	claudeAgent string
}

// Everything derived from one file generation is discarded together on reset.
type analyticsTranscript struct {
	offset        int64
	resumedClaude *startupFileStamp
	rest          []byte
	skipping      bool
	model, tier   string
	analyticsSeries
	codexCounts  analyticsSeries
	codexTotal   analyticsUsage
	codexContext codexContextWeights
	agyContext   agyContextWeights
	claudePlan   claudePlanState
	claudeLimits map[string]float64
	used, window float64
	file         os.FileInfo
}

var analyticsFiles sync.Map
var analyticsPaths sync.Map

func analyticsPath(provider, id string) string {
	if id == "" || filepath.Base(id) != id {
		return ""
	}
	key := provider + ":" + id
	if provider == "codex" {
		key += "\x00" + providerHome(provider)
	}
	if value, ok := analyticsPaths.Load(key); ok {
		p := value.(string)
		if provider != "antigravity" || filepath.Base(p) == "transcript_full.jsonl" {
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	var found string
	switch provider {
	case "codex":
		found = findCodexRollout(id)
	case "claude":
		found = findClaudeTranscript(id, false)
	default:
		found = findAgyTranscript(id, "transcript_full.jsonl", "transcript.jsonl")
	}
	if found != "" {
		analyticsPaths.Store(key, found)
	}
	return found
}

// Roots are searched in priority order. A zero depth leaves traversal unrestricted.
func findTranscriptFile(roots []string, depth int, match func(string) bool) string {
	for _, root := range roots {
		var found string
		_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if !entry.IsDir() && match(entry.Name()) {
				found = path
				return filepath.SkipAll
			}
			if depth > 0 && entry.IsDir() && path != root {
				relative, _ := filepath.Rel(root, path)
				if strings.Count(relative, string(filepath.Separator)) >= depth {
					return filepath.SkipDir
				}
			}
			return nil
		})
		if found != "" {
			return found
		}
	}
	return ""
}

func analyticsPrice(provider, model string, raw M) M {
	if provider != "claude" {
		custom := providerMap(raw[provider+"Prices"])
		if val := providerMap(custom[model]); len(val) > 0 {
			return val
		}
		if provider == "antigravity" {
			base := model
			for _, s := range []string{"-none", "-minimal", "-low", "-medium", "-high", "-xhigh", "-max"} {
				base = strings.TrimSuffix(base, s)
			}
			if val := providerMap(custom[base]); len(val) > 0 {
				return val
			}
			if strings.HasPrefix(base, "claude-") {
				price := analyticsPrice("claude", base, raw)
				if len(price) > 0 {
					return M{"input": N(price, "input"), "cachedInput": N(price, "cache_read"), "output": N(price, "output")}
				}
			}
		}
	}
	models := providerMap(analyticsPrices[provider])
	model, _, _ = strings.Cut(model, "[")
	if dash := strings.LastIndexByte(model, '-'); dash > 0 && len(model)-dash == 9 &&
		strings.IndexFunc(model[dash+1:], func(r rune) bool { return r < '0' || r > '9' }) < 0 {
		model = model[:dash]
	}
	return providerMap(models[model])
}
func analyticsCharge(provider string, u analyticsUsage, config M) (float64, float64, bool, bool) {
	p := analyticsPrice(provider, u.Model, config)
	noCache := u.Read == 0 && u.Write5 == 0 && u.Write1 == 0
	if len(p) == 0 {
		return 0, 0, false, noCache
	}
	if provider == "codex" {
		return codexCharge(p, u)
	}
	if provider == "claude" {
		long := providerMap(p["long_prompt"])
		if len(long) > 0 && u.Fresh+u.Read+u.Write1+u.Write5 > N(long, "above_prompt_tokens") {
			p = long
		}
		cost := (u.Fresh*N(p, "input") + u.Read*N(p, "cache_read") + u.Write5*N(p, "cache_write_5m") + u.Write1*N(p, "cache_write_1h") + u.Output*N(p, "output")) / 1e6
		saved := (u.Read*(N(p, "input")-N(p, "cache_read")) - u.Write5*(N(p, "cache_write_5m")-N(p, "input")) - u.Write1*(N(p, "cache_write_1h")-N(p, "input"))) / 1e6
		return cost, saved, true, true
	}
	cost := (u.Fresh*N(p, "input") + u.Read*N(p, "cachedInput") + u.Output*N(p, "output")) / 1e6
	return cost, u.Read * (N(p, "input") - N(p, "cachedInput")) / 1e6, true, true
}

func (s *analyticsSeries) accumulate(provider string, u analyticsUsage, config M, direction int) {
	sign := float64(direction)
	s.input += sign * u.inputTokens()
	s.cached += sign * u.Read
	s.write5 += sign * u.Write5
	s.write1 += sign * u.Write1
	s.output += sign * u.Output
	cost, saved, priced, savingsKnown := analyticsCharge(provider, u, config)
	s.cost += sign * cost
	s.saved += sign * saved
	if priced {
		s.pricedRequests += direction
	}
	if savingsKnown {
		s.savingsSamples += direction
	}
}

func (s *analyticsSeries) add(provider, id string, u analyticsUsage, config M) {
	s.provider = provider
	// Transcripts repeat the same strings across many separately decoded
	// requests. Share them within a run without retaining a global dictionary.
	if s.last != nil {
		if u.Model == s.last.Model {
			u.Model = s.last.Model
		}
		if u.Tier == s.last.Tier {
			u.Tier = s.last.Tier
		}
	}
	if sample := s.seen[id]; sample != nil {
		old := sample.analyticsUsage
		if old.At > 0 {
			u.At = old.At
		}
		if old == u {
			return
		}
		s.heatmap.replace(sample.index, old, u)
		s.accumulate(provider, old, config, -1)
		// The recent window and last request observe the same corrected sample.
		sample.analyticsUsage = u
		s.accumulate(provider, u, config, 1)
		return
	}
	sample := &analyticsSample{analyticsUsage: u, index: s.count}
	if id != "" {
		if s.seen == nil {
			s.seen = map[string]*analyticsSample{}
		}
		s.seen[id] = sample
	}
	s.accumulate(provider, u, config, 1)
	s.last = sample
	s.heatmap.append(s.count, u)
	s.requests = append(s.requests, sample)
	if len(s.requests) > 200 {
		s.cacheBeforeRecent.observe(provider, s.requests[0].analyticsUsage)
		s.requests[0] = nil
		s.requests = s.requests[1:]
	}
	s.count++
}

func codexCountUsage(value M) analyticsUsage {
	input := max(0, N(value, "input_tokens"))
	details := providerMap(value["input_tokens_details"])
	cacheAmount := func(key, detailKey string) float64 {
		if value[key] == nil {
			return N(details, detailKey)
		}
		return N(value, key)
	}
	read := min(input, max(0, cacheAmount("cached_input_tokens", "cached_tokens")))
	write := min(input-read, max(0, cacheAmount("cache_write_input_tokens", "cache_write_tokens")))
	longWrite := N(providerMap(details["cache_write_tokens_details"]), "ttl_12h_tokens")
	return analyticsUsage{Read: read, Write5: write, CodexWrite12h: min(write, max(0, longWrite)), Fresh: input - read - write, Output: max(0, N(value, "output_tokens"))}
}

func (s *analyticsState) codexTokenCount(record, info M, config M) {
	last := providerMap(info["last_token_usage"])
	if window := N(info, "model_context_window"); len(last) > 0 && window > 0 {
		s.used = N(last, "input_tokens") + N(last, "output_tokens")
		s.window = window
	}

	// A token_count can be emitted repeatedly for the same completed request.
	// Its cumulative totals distinguish that from separate requests of equal size.
	total := codexCountUsage(providerMap(info["total_token_usage"]))
	usage := codexCountUsage(last)
	if total == (analyticsUsage{}) || total == s.codexTotal || usage == (analyticsUsage{}) {
		return
	}
	previous := s.codexTotal
	s.codexTotal = total
	usage.Model = s.model
	usage.Tier = s.tier
	usage.At = s.codexCounts.last.value().At
	if at, err := time.Parse(time.RFC3339Nano, S(record, "timestamp")); err == nil {
		usage.At = at.UnixMilli()
	}
	s.codexCounts.add("codex", "", usage, config)

	// If the rollout starts with an existing cumulative total or misses a
	// report, keep the known token counts without inventing request details or costs.
	fresh := total.Fresh - previous.Fresh - usage.Fresh
	read := total.Read - previous.Read - usage.Read
	write := total.Write5 - previous.Write5 - usage.Write5
	output := total.Output - previous.Output - usage.Output
	if fresh >= 0 && read >= 0 && write >= 0 && output >= 0 && fresh+read+write+output > 0 {
		s.codexCounts.input += fresh + read + write
		s.codexCounts.cached += read
		s.codexCounts.write5 += write
		s.codexCounts.output += output
		s.codexCounts.missingCost = true
		s.codexCounts.missingSavings = s.codexCounts.missingSavings || read+write > 0
	}
}
func (s *analyticsState) line(provider string, line []byte, config M) {
	if provider == "codex" && s.readCodexContextLine(line) {
		return
	}
	if provider == "claude" && s.readClaudeAnalyticsLine(line, config) {
		return
	}
	var r M
	if json.Unmarshal(line, &r) != nil {
		return
	}
	s.lineRecord(provider, r, int64(len(line)), config)
}

func (s *analyticsState) lineRecord(provider string, r M, size int64, config M) {
	kind := S(r, "type")
	var u analyticsUsage
	var id string
	switch provider {
	case "claude":
		if s.claudeAgent == "" {
			s.claudePlan.observe(r)
		} else if agent := S(r, "agentId"); agent != "" && agent != s.claudeAgent {
			return
		} else if kind == "result" {
			for model, value := range providerMap(r["modelUsage"]) {
				if window := N(providerMap(value), "contextWindow"); window > 0 {
					if s.claudeLimits == nil {
						s.claudeLimits = map[string]float64{}
					}
					s.claudeLimits[model] = window
				}
			}
		}
		if kind != "assistant" {
			return
		}
		message := providerMap(r["message"])
		s.recordClaudeAnalytics(cmp.Or(S(message, "id"), S(r, "uuid")), S(message, "model"), providerMap(message["usage"]), r["timestamp"], config)
		return
	case "codex":
		payload := providerMap(r["payload"])
		s.codexContext.record(kind, payload, size)
		event := S(payload, "type")
		if kind == "turn_context" || event == "thread_settings_applied" {
			settings := payload
			if kind != "turn_context" {
				settings = providerMap(payload["thread_settings"])
			}
			if model := S(settings, "model"); model != "" || kind == "turn_context" {
				s.model = model
			}
			if _, ok := settings["service_tier"]; ok {
				s.tier = S(settings, "service_tier")
			}
			return
		}
		if event == "token_count" {
			s.codexTokenCount(r, providerMap(payload["info"]), config)
			return
		}
		if kind != "token_usage_record" && event != "token_usage_record" {
			return
		}
		usage := providerMap(payload["usage"])
		if len(usage) == 0 {
			return
		}
		u = codexCountUsage(usage)
		u.Model = cmp.Or(S(payload, "model"), s.model)
		u.Tier = cmp.Or(S(payload, "service_tier"), s.tier)
		u.At = providerStamp(r["timestamp"])
		id = cmp.Or(S(payload, "response_id"), S(payload, "id"))
	case "antigravity":
		s.agyContext.record(kind, r)
		if kind != "PLANNER_RESPONSE" || r["input_tokens"] == nil && r["cache_read_tokens"] == nil && r["output_tokens"] == nil {
			return
		}
		u.Model = s.agyContext.model
		u.At = providerStamp(r["created_at"])
		u.Fresh = N(r, "input_tokens")
		u.Read = N(r, "cache_read_tokens")
		u.Output = N(r, "output_tokens")
		if used := u.Fresh + u.Read + u.Output; used > 0 {
			s.used = used
		}
		id = S(r, "id")
		if step, ok := reportedAmount(r, "step_index"); id == "" && ok && step == math.Trunc(step) {
			id = "step:" + strconv.FormatFloat(step, 'f', 0, 64)
		}
	default:
		return
	}
	if u.At <= 0 {
		u.At = s.last.value().At
	}
	s.add(provider, id, u, config)
}

// Decode usage and plan identifiers without materializing transcript content.
// Plan mutations and scoped result rows still use the complete record.
func (s *analyticsState) readClaudeAnalyticsLine(line []byte, config M) bool {
	var row struct {
		Type        string `json:"type"`
		Agent       string `json:"agentId"`
		UUID        string `json:"uuid"`
		Timestamp   any    `json:"timestamp"`
		IsSidechain bool   `json:"isSidechain"`
		Message     struct {
			ID      string `json:"id"`
			Model   string `json:"model"`
			Usage   M      `json:"usage"`
			Content []struct {
				Type  string `json:"type"`
				Name  string `json:"name"`
				UseID string `json:"tool_use_id"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &row) != nil {
		return false
	}
	if s.claudeAgent != "" {
		if row.Agent != "" && row.Agent != s.claudeAgent {
			return true
		}
		if row.Type == "result" {
			return false
		}
	} else if !row.IsSidechain && (row.Type == "user" || row.Type == "assistant") {
		for _, block := range row.Message.Content {
			if block.Type == "tool_use" && claudePlanTool(block.Name) {
				return false
			}
			if block.Type == "tool_result" {
				if _, pending := s.claudePlan.creating[block.UseID]; pending {
					return false
				}
			}
		}
	}
	if row.Type == "assistant" {
		s.recordClaudeAnalytics(cmp.Or(row.Message.ID, row.UUID), row.Message.Model, row.Message.Usage, row.Timestamp, config)
	}
	return true
}

func (s *analyticsState) recordClaudeAnalytics(id, model string, usage M, timestamp any, config M) {
	if len(usage) == 0 {
		return
	}
	if s.resumedClaude != nil && id != "" {
		id = claudeUsageKey(id)
	}
	u := claudeAnalyticsUsage(model, usage, s.seen[id].value())
	used := u.inputTokens() + u.Output
	if s.claudeAgent != "" && (id == "" || u.Model == "<synthetic>" || used == 0) {
		return
	}
	s.used = used
	u.At = providerStamp(timestamp)
	if u.At <= 0 {
		u.At = s.last.value().At
	}
	s.add("claude", id, u, config)
}

func claudeAnalyticsUsage(model string, usage M, previous analyticsUsage) analyticsUsage {
	u := previous
	if model != "" {
		u.Model = model
	}
	for _, field := range [...]struct {
		key   string
		value *float64
	}{{"input_tokens", &u.Fresh}, {"cache_read_input_tokens", &u.Read}, {"output_tokens", &u.Output}} {
		if value, ok := reportedAmount(usage, field.key); ok {
			*field.value = value
		}
	}
	if write, ok := reportedAmount(usage, "cache_creation_input_tokens"); ok {
		long, known := reportedAmount(providerMap(usage["cache_creation"]), "ephemeral_1h_input_tokens")
		if !known && write == previous.Write5+previous.Write1 {
			long = previous.Write1
		}
		u.Write1 = min(write, long)
		u.Write5 = write - u.Write1
	}
	return u
}
func readAnalyticsTranscript(provider, path string, config M, project func(*analyticsState, int64)) error {
	if path == "" {
		return os.ErrNotExist
	}
	return readAnalyticsFile(path, provider, "", config, nil, project)
}

// Read and project with the same cursor lock. Scoped agent logs pass an
// already checked file handle and a cache key distinct from the parent log.
func readAnalyticsFile(key, provider, agent string, config M, file *os.File, project func(*analyticsState, int64)) error {
	value, found := analyticsFiles.Load(key)
	if !found {
		value, _ = analyticsFiles.LoadOrStore(key, &analyticsState{})
	}
	s := value.(*analyticsState)
	s.mu.Lock()
	defer s.mu.Unlock()
	if file == nil {
		var err error
		file, err = os.Open(key)
		if err != nil {
			return err
		}
		defer file.Close()
	}
	s.claudeAgent = agent
	size, err := s.readFile(provider, file, config)
	if err == nil {
		project(s, size)
	}
	return err
}

func analyticsRead(provider, path string, config M) (stats, detail M, err error) {
	return readAnalyticsResult(provider, path, config, true)
}

func readAnalyticsResult(provider, path string, config M, withDetail bool) (stats, detail M, err error) {
	err = readAnalyticsTranscript(provider, path, config, func(s *analyticsState, size int64) {
		series := &s.analyticsSeries
		if provider == "codex" {
			counts := &s.codexCounts
			// Keep explicit cache writes when both sources cover the same usage.
			if series.count == 0 || counts.last.value().At >= series.last.value().At &&
				counts.input >= series.input && counts.output >= series.output &&
				(counts.input > series.input || counts.output > series.output) {
				series = counts
			}
		}
		stats, detail = series.project(size, withDetail)
	})
	return stats, detail, err
}

func (s *analyticsState) readFile(provider string, f *os.File, config M) (int64, error) {
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if s.file != nil && logFileChanged(s.file, info, s.offset, true) {
		s.resetTranscript()
	}
	s.file = info
	if info.Size() == s.offset {
		return s.offset, nil
	}
	window := io.NewSectionReader(f, s.offset, info.Size()-s.offset)
	return s.readUntil(provider, window, info.Size(), config)
}

// Parse whole records directly out of a reusable buffer. Only a line that
// crosses a buffer or append boundary needs an owned copy.
func (s *analyticsState) readUntil(provider string, f io.Reader, end int64, config M) (int64, error) {
	reader := bufio.NewReaderSize(io.LimitReader(f, end-s.offset), 64<<10)
	buffer := logLineBuffer{oversized: s.skipping}
	for s.offset < end {
		line, consumed, err := buffer.read(reader, s.rest, -1, 32<<20)
		s.offset += consumed
		if err != nil && (err != io.EOF || s.offset != end) {
			// EOF before the stat size indicates a concurrent rewrite.
			s.resetTranscript()
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return 0, err
		}
		switch {
		case buffer.oversized:
			// Keep the cursor even when one row is too large. Its suffix may
			// arrive on a later append and must not become a separate record.
			s.rest = nil
			buffer.oversized = err == io.EOF
			s.missingCost, s.missingSavings = true, true
			s.codexCounts.missingCost, s.codexCounts.missingSavings = true, true
		case err == io.EOF:
			s.rest = bytes.Clone(line)
		default:
			s.line(provider, line[:len(line)-1], config)
			s.rest = nil
		}
	}
	s.skipping = buffer.oversized
	return s.offset, nil
}

// Count the entire row, returning its contents only if it fits in the buffer.
func readSmallLogLine(reader *bufio.Reader) ([]byte, int64, error) {
	return readLogLine(reader, 0)
}

// A zero limit keeps raw bytes for offset tracking and discards fragmented
// lines, while a negative limit retains them. A positive limit keeps text
// without the line ending, up to the cap.
// Both modes drain oversized rows so the next read starts at a new line.
func readLogLine(reader *bufio.Reader, limit int) ([]byte, int64, error) {
	return readLogLineWithPrefix(reader, nil, limit, 0)
}

func readLogLineWithPrefix(reader *bufio.Reader, prefix []byte, limit, rawCap int) (line []byte, consumed int64, err error) {
	var buffer logLineBuffer
	line, consumed, err = buffer.read(reader, prefix, limit, rawCap)
	if buffer.oversized && (err == nil || err == io.EOF) {
		err = errors.New("Transcript line exceeds 32 MB")
	}
	return
}

// Keep one scratch slice for fragmented rows in each scan. Returned bytes are
// valid until the next read, whether backed by this slice or the buffered reader.
type logLineBuffer struct {
	scratch   []byte
	oversized bool
}

func (b *logLineBuffer) read(reader *bufio.Reader, prefix []byte, limit, rawCap int) (line []byte, consumed int64, err error) {
	line = prefix
	usingScratch := false
	for {
		var part []byte
		var more bool
		if limit <= 0 {
			part, err = reader.ReadSlice('\n')
			more = err == bufio.ErrBufferFull
		} else {
			part, more, err = reader.ReadLine()
		}
		consumed += int64(len(part))
		if rawCap > 0 && err == nil {
			rawCap++ // The last fragment includes a newline.
		}
		if b.oversized || rawCap > 0 && len(line)+len(part) > rawCap {
			b.oversized = true
			if more {
				continue
			}
			return nil, consumed, err
		}
		if !more && len(line) == 0 && consumed == int64(len(part)) && (limit <= 0 || consumed <= int64(limit)) {
			return part, consumed, err
		}
		if limit >= 0 && consumed > int64(limit) {
			line = nil
		} else {
			if !usingScratch {
				b.scratch = append(b.scratch[:0], line...)
				usingScratch = true
			}
			b.scratch = append(b.scratch, part...)
			line = b.scratch
		}
		if !more {
			return
		}
	}
}

func readCompleteLogLines(reader *bufio.Reader, offset *int64, limit int, visit func([]byte)) error {
	var buffer logLineBuffer
	for {
		line, length, err := buffer.read(reader, nil, limit, 0)
		if err == io.EOF {
			return nil // Leave an incomplete row for the next pass.
		}
		if err != nil {
			return err
		}
		*offset += length
		visit(line)
	}
}

func logFileChanged(previous, current os.FileInfo, offset int64, checkModTime bool) bool {
	return previous == nil || !os.SameFile(previous, current) || current.Size() < offset ||
		checkModTime && current.Size() == offset && !current.ModTime().Equal(previous.ModTime())
}

func afterFirstLogLine(data []byte) []byte {
	_, tail, _ := bytes.Cut(data, []byte{'\n'})
	return tail
}

func completeLogLines(data []byte) []byte {
	return data[:bytes.LastIndexByte(data, '\n')+1]
}

func (s *analyticsState) resetTranscript() {
	s.analyticsTranscript = analyticsTranscript{}
}

func analyticsCacheHit(read, input float64) float64 {
	if input > 0 {
		return read / input
	}
	return 0
}

func (s *analyticsSeries) mergeUsage(stats M) {
	stats["partial"] = B(stats, "partial") || s.pricedRequests < s.count || s.missingCost
	if s.pricedRequests > 0 {
		stats["costUsd"] = N(stats, "costUsd") + s.cost
	}
	if s.count > 0 {
		tokens := providerMap(stats["tokens"])
		tokens["input"], tokens["cached"], tokens["output"] = N(tokens, "input")+s.input, N(tokens, "cached")+s.cached, N(tokens, "output")+s.output
		stats["tokens"] = tokens
	}
}

func (s *analyticsSeries) result(size int64) (M, M) {
	return s.project(size, true)
}

func (s *analyticsSeries) project(size int64, withDetail bool) (M, M) {
	// Replay the corrected window for the cache TTL even when the caller
	// only needs stats. Keep request maps and heatmap copies out of refreshes.
	cache := s.cacheBeforeRecent
	var recent []M
	if withDetail {
		recent = make([]M, 0, len(s.requests))
	}
	for _, u := range s.requests {
		if withDetail {
			var gap any
			if cache.at > 0 {
				gap = u.At - cache.at
			}
			recent = append(recent, M{"at": u.At, "model": u.Model, "read": u.Read, "write5m": u.Write5, "write1h": u.Write1, "uncached": u.Fresh, "output": u.Output, "gapMs": gap})
		}
		cache.observe(s.provider, u.analyticsUsage)
	}
	var summary any
	if s.count > 0 {
		summary = M{"lastAt": s.last.At, "ttlMs": cache.ttl, "lastHit": analyticsCacheHit(s.last.Read, s.last.inputTokens())}
	}
	stats := M{"costUsd": nil, "bytes": size, "cache": summary}
	s.mergeUsage(stats)
	stats["savedKnown"], stats["savedPartial"] = s.savingsSamples > 0, s.savingsSamples < s.count || s.missingSavings
	if s.savingsSamples > 0 {
		stats["savedUsd"] = s.saved
	}
	if !withDetail {
		return stats, nil
	}
	sort.SliceStable(recent, func(i, j int) bool { return N(recent[i], "at") > N(recent[j], "at") })
	detail := M{"summary": summary, "totals": M{"read": s.cached, "write5m": s.write5, "write1h": s.write1, "uncached": max(0, s.input-s.cached-s.write5-s.write1), "requests": s.count, "hitRate": analyticsCacheHit(s.cached, s.input)}, "expiredCount": cache.expired, "recent": recent}
	if len(s.heatmap.Cells) > 0 {
		detail["heatmap"] = cacheHeatmap{
			RequestsPerCell: s.heatmap.RequestsPerCell,
			Cells:           append([]cacheHeatmapCell(nil), s.heatmap.Cells...),
		}
	}
	detail["savedKnown"], detail["savedPartial"] = stats["savedKnown"], stats["savedPartial"]
	if s.savingsSamples > 0 {
		detail["savedUsd"] = stats["savedUsd"]
	}
	return stats, detail
}
func analyticsSessionID(info M) string {
	id := S(info, "externalId")
	if id == "" && S(info, "provider") == "codex" {
		return S(info, "codexAgentThread")
	}
	return id
}

func (a *App) analytics(rec *Record) (M, M, error) {
	return a.sessionAnalytics(rec, true)
}

func claudeAnalyticsPaths(path string) ([]string, error) {
	if path == "" {
		return nil, os.ErrNotExist
	}
	paths := []string{path}
	dir := filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents")
	children, err := os.ReadDir(dir)
	for _, child := range children {
		if strings.HasSuffix(child.Name(), ".jsonl") {
			paths = append(paths, filepath.Join(dir, child.Name()))
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return paths, err
}

func mergeClaudeChildUsage(stats M, s *analyticsState, size int64) {
	stats["bytes"] = N(stats, "bytes") + float64(size)
	s.mergeUsage(stats)
}

func (a *App) sessionAnalytics(rec *Record, withDetail bool) (M, M, error) {
	p, id := S(rec.Info, "provider"), analyticsSessionID(rec.Info)
	path := analyticsPath(p, id)
	if p == "claude" {
		a.restoreClaudeAnalytics(path, rec.Info)
	}
	stats, detail, err := readAnalyticsResult(p, path, a.Config.Raw, withDetail)
	if err != nil {
		return nil, nil, err
	}
	if p == "claude" {
		paths, _ := claudeAnalyticsPaths(path)
		for _, child := range paths[1:] {
			a.restoreClaudeAnalytics(child, nil)
			_ = readAnalyticsTranscript(p, child, a.Config.Raw, func(s *analyticsState, size int64) {
				mergeClaudeChildUsage(stats, s, size)
			})
		}
	}
	return stats, detail, nil
}
func (a *App) refreshAnalytics(rec *Record) {
	// Opening a saved page should not replay a multi-GB rollout just to
	// reproduce the saved summary. Explicit cache details still scan it.
	if S(rec.Info, "provider") == "codex" && !B(rec.Info, "live") && !B(rec.Info, "pcTurnActive") && !busySession(rec.Info) {
		a.Store.mu.RLock()
		pending := a.Store.deferred[S(rec.Info, "id")]
		a.Store.mu.RUnlock()
		if size := int64(N(providerMap(rec.Info["stats"]), "bytes")); pending != nil && size > 0 {
			info, err := os.Stat(analyticsPath("codex", analyticsSessionID(rec.Info)))
			if err == nil && info.Size() == size && !info.ModTime().After(pending.file.ModTime()) {
				return
			}
		}
	}
	if a.readSessionAnalytics(rec) {
		a.Store.noteSessionDetails(S(rec.Info, "id"), detailPersisted)
	}
}

func (a *App) readSessionAnalytics(rec *Record) bool {
	id := S(rec.Info, "id")
	if _, refreshing := a.analyticsBusy.LoadOrStore(id, struct{}{}); refreshing {
		return false
	}
	defer a.analyticsBusy.Delete(id)
	if S(rec.Info, "provider") == "claude" && a.reuseClaudeAnalytics(rec.Info, "stats") {
		return false
	}
	needModel := S(rec.Info, "provider") == "antigravity" && agyModelUnset(S(rec.Info, "model"))
	stats, detail, err := a.sessionAnalytics(rec, needModel)
	if err != nil {
		return false
	}
	changed := a.Store.applyAnalyticsStats(rec, stats)
	if needModel {
		for _, request := range providerRows(detail["recent"]) {
			if model := S(request, "model"); !agyModelUnset(model) {
				a.Store.fillAgyConfig(rec, M{"model": model})
				break
			}
		}
	}
	return changed
}

func (a *App) refreshClaudePlan(rec *Record) {
	if a.reuseClaudeAnalytics(rec.Info, "plan") {
		return
	}
	path := analyticsPath("claude", S(rec.Info, "externalId"))
	a.restoreClaudeAnalytics(path, rec.Info)
	_ = readAnalyticsTranscript("claude", path, a.Config.Raw, func(s *analyticsState, _ int64) {
		if s.claudePlan.touched {
			if plan := s.claudePlan.snapshot(); a.Store.applyClaudePlan(rec, plan) {
				rec.Info["plan"] = plan
			}
		}
	})
}

func (s *Store) applyClaudePlan(source *Record, plan M) bool {
	return s.updateCurrentSource(source, "claude", func(id string, current *Record) bool {
		if S(current.Info, "resumeAt") != S(source.Info, "resumeAt") {
			return false
		}
		s.replaceAnalyticsFieldLocked(id, current, "plan", current.Info["plan"], plan)
		return true
	})
}

func (s *Store) applyAnalyticsStats(source *Record, stats M) bool {
	provider := S(source.Info, "provider")
	return s.updateCurrentSource(source, provider, func(id string, current *Record) bool {
		previous := providerMap(current.Info["stats"])
		stats, tokensChanged := mergedAnalyticsStats(provider, previous, stats)
		return s.replaceAnalyticsFieldLocked(id, current, "stats", previous, stats) &&
			(tokensChanged || N(providerMap(stats["cache"]), "lastAt") != N(providerMap(previous["cache"]), "lastAt"))
	})
}

func mergedAnalyticsStats(provider string, previous, stats M) (M, bool) {
	tokens, prior := providerMap(stats["tokens"]), providerMap(previous["tokens"])
	tokensChanged := N(tokens, "input") != N(prior, "input") || N(tokens, "cached") != N(prior, "cached") || N(tokens, "output") != N(prior, "output")
	if stats["cache"] == nil && len(tokens) == 0 && len(previous) > 0 {
		// No usage samples in this read. Keep the last cache and totals snapshot.
		bytes := stats["bytes"]
		stats = clone(previous)
		stats["bytes"] = bytes
	}
	if S(previous, "costSource") == "provider" {
		partial := tokensChanged || B(previous, "partial")
		// ACP reports its cumulative cost independently of the transcript token counts.
		if provider == "antigravity" || provider == "claude" && len(tokens) > 0 && (!partial || stats["costUsd"] == nil) {
			stats["costUsd"], stats["costSource"], stats["partial"] = previous["costUsd"], "provider", provider == "claude" && partial
		}
	}
	return stats, tokensChanged
}

func (s *Store) replaceAnalyticsFieldLocked(id string, rec *Record, field string, before any, after M) bool {
	old, _ := json.Marshal(before)
	next, _ := json.Marshal(after)
	if bytes.Equal(old, next) {
		return false
	}
	s.applyInfoPatchLocked(id, rec, M{field: after}, false)
	return true
}
