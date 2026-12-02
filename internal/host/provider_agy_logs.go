package host

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"iter"
	stdmaps "maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

type agyLogHub struct {
	p        *nativeProvider
	mu       sync.Mutex
	closed   bool
	children map[agyLogKey]string
	tasks    map[agyLogKey]agyBackgroundTask
	stops    map[agyLogKey]context.CancelFunc
	reports  map[agyLogKey]string
}

type agyLogKey struct{ sid, source string }

type agyBackgroundTask struct {
	entryID           string
	transcriptEntryID string
	live              bool
	finished          string
}

// The caller selects a window after checking the open file's current metadata.
func readAgyLog(path string, limit int64, offset func(os.FileInfo) (int64, bool)) ([]byte, error) {
	file, info, err := openRegularFile(path, nil, nil)
	if file == nil {
		return nil, err
	}
	defer file.Close()
	start, ok := offset(info)
	if !ok {
		return nil, nil
	}
	return io.ReadAll(io.NewSectionReader(file, start, limit))
}

type agyLogTail struct{ size, modified int64 }

func (t *agyLogTail) read(path string, limit int64, rereadRewrites bool) ([]byte, error) {
	return readAgyLog(path, limit, func(info os.FileInfo) (int64, bool) {
		size, modified := info.Size(), info.ModTime().UnixNano()
		if size == t.size && (!rereadRewrites || modified == t.modified) {
			return 0, false
		}
		t.size, t.modified = size, modified
		return max(0, size-limit), true
	})
}

func agyLogRows(data []byte) iter.Seq[M] {
	return func(yield func(M) bool) {
		for line := range bytes.Lines(data) {
			if row, err := decodeJSON[M](line, nil); err == nil && !yield(row) {
				return
			}
		}
	}
}

func (p *nativeProvider) agyHub() *agyLogHub {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.agyLogs == nil {
		p.agyLogs = &agyLogHub{
			p: p, children: map[agyLogKey]string{}, tasks: map[agyLogKey]agyBackgroundTask{},
			stops: map[agyLogKey]context.CancelFunc{}, reports: map[agyLogKey]string{},
		}
	}
	return p.agyLogs
}
func (p *nativeProvider) closeAgyLogs() {
	p.mu.Lock()
	hub := p.agyLogs
	p.mu.Unlock()
	if hub == nil {
		return
	}
	hub.mu.Lock()
	hub.closed = true
	for _, stop := range hub.stops {
		stop()
	}
	liveSessions := map[string]bool{}
	for key, task := range hub.tasks {
		if task.live {
			liveSessions[key.sid] = true
		}
	}
	clear(hub.tasks)
	for sid := range liveSessions {
		p.store.Update(sid, M{"backgroundCommandCount": 0}, false)
	}
	hub.mu.Unlock()
}
func (h *agyLogHub) stopSession(sid string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for key, stop := range h.stops {
		if key.sid == sid {
			stop()
			delete(h.stops, key)
			delete(h.children, key)
		}
	}
	belongsToSession := func(key agyLogKey, _ string) bool { return key.sid == sid }
	stdmaps.DeleteFunc(h.reports, belongsToSession)
	stdmaps.DeleteFunc(h.tasks, func(key agyLogKey, _ agyBackgroundTask) bool { return key.sid == sid })
}

var agyChildID = regexp.MustCompile(`(?i)"conversationId"\s*:\s*"([a-f0-9-]{36})"`)
var agyChildURI = regexp.MustCompile(`(?i)"logAbsoluteUri"\s*:\s*"(file:///[^"]+)"`)
var agyBackgroundID = regexp.MustCompile(`(?i)running as a background task with task id:\s*(\S+)`)
var agyBackgroundURI = regexp.MustCompile(`(?i)Task logs are available at:\s*(file:///\S+)`)
var agyReport = regexp.MustCompile(`(?is)sender=([a-f0-9-]{36}(?:/[\w-]+)?)[^\n]*?content=(.*?)(?:</SYSTEM_MESSAGE>|$)`)
var agyTaskCode = regexp.MustCompile(`(?i)exited with code\s+(-?\d+)`)

func agyLogPath(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "file" || u.Host != "" && u.Host != "localhost" {
		return ""
	}
	path, err := url.PathUnescape(u.EscapedPath())
	if err != nil {
		return ""
	}
	if len(path) > 2 && path[0] == '/' && path[2] == ':' {
		path = path[1:]
	}
	path = filepath.FromSlash(path)
	if !filepath.IsAbs(path) {
		return ""
	}
	return path
}
func agyParseLogLink(raw string, id, uri *regexp.Regexp) (string, string) {
	m := id.FindStringSubmatch(raw)
	if m == nil {
		return "", ""
	}
	path := ""
	if match := uri.FindStringSubmatch(raw); match != nil {
		path = agyLogPath(match[1])
	}
	return m[1], path
}
func agyParseChild(raw string) (string, string) {
	return agyParseLogLink(raw, agyChildID, agyChildURI)
}
func agyParseBackground(raw string) (string, string, string) {
	id, path := agyParseLogLink(raw, agyBackgroundID, agyBackgroundURI)
	if id == "" {
		return "", "", ""
	}
	_, output, _ := strings.Cut(raw, "Log output:\n")
	output, _, _ = strings.Cut(output, "\nYOU MUST")
	return id, path, strings.TrimRight(strings.ReplaceAll(output, "\r\n", "\n"), "\n")
}

type agyAgentDescription struct{ title, prompt string }

func describeAgyAgent(name string, args M, transcript bool) (agyAgentDescription, bool) {
	description := agyAgentDescription{S(args, "Role"), S(args, "Prompt")}
	invoked := strings.Contains(strings.ToLower(name), "invoke_subagent")
	if transcript {
		description.title = cmp.Or(description.title, S(args, "TypeName"))
		return description, invoked || description.prompt != "" && (args["TypeName"] != nil || args["Role"] != nil)
	}
	return description, invoked || args["Prompt"] != nil && args["Role"] != nil
}

func agyToolEntry(id, tool, title, status string, raw any, full bool, description agyAgentDescription, agent bool) M {
	entry := M{"id": id, "kind": "tool"}
	if status != "" {
		entry["status"] = status
	}
	if agent {
		entry["tool"], entry["title"], entry["detail"] = "Agent", description.title, description.prompt
	} else if full {
		entry["tool"], entry["title"], entry["detail"] = tool, title, providerPretty(raw)
	}
	return entry
}

type agyTranscriptProjection struct {
	provider *nativeProvider
	hub      *agyLogHub // Live watchers can report directly and attach more logs.
	sid      string
	parent   *string // Only child logs project rows beneath an agent card.
	aliases  map[agyAgentDescription]string
	pending  []string
}

func (p *agyTranscriptProjection) projectRootRows(external string, rows iter.Seq[M], seen map[string]bool) {
	for row := range rows {
		p.project(fmt.Sprintf("pc:%s:%.0f", external, N(row, "step_index")), row, p.hub != nil || seen[S(row, "_transcript_hash")])
	}
}

func (p *agyTranscriptProjection) project(id string, row M, known bool) {
	switch S(row, "type") {
	case "USER_INPUT":
		if p.hub != nil || known {
			return
		}
		text := S(row, "content")
		if _, rest, ok := strings.Cut(text, "<USER_REQUEST>"); ok {
			if request, _, ok := strings.Cut(rest, "</USER_REQUEST>"); ok {
				text = request
			}
		}
		p.provider.store.Add(p.sid, M{"id": id, "ts": providerStamp(row["created_at"]), "kind": "user", "text": strings.TrimSpace(text), "title": "From PC"})
	case "SYSTEM_MESSAGE":
		if p.hub != nil {
			p.hub.report(p.sid, S(row, "content"))
		}
	case "PLANNER_RESPONSE":
		p.appendPlanner(id, row, known)
	default:
		p.toolResult(id, row, known)
	}
}

func (p *agyTranscriptProjection) toolResult(id string, row M, known bool) {
	content, status := S(row, "content"), "done"
	if S(row, "status") == "ERROR" {
		status = "error"
	}
	if len(p.pending) == 0 {
		if p.parent != nil && content != "" {
			p.provider.store.Add(p.sid, M{"id": id, "parent": *p.parent, "ts": providerStamp(row["created_at"]), "kind": "tool", "tool": strings.ToLower(S(row, "type")), "output": providerTruncate(content, 20000), "status": status})
		}
		return
	}
	toolID := p.pending[0]
	p.pending = p.pending[1:]
	if p.hub != nil {
		if p.parent == nil {
			status = "" // Root watching links logs without rewriting the tool output.
		}
		p.hub.observeTool(p.sid, toolID, content, "", status, true, nil)
		return
	}
	if !known {
		if child, _ := agyParseChild(content); child != "" && status != "error" {
			status = "running"
		}
		if task, _, _ := agyParseBackground(content); task != "" {
			status = "running"
		}
		p.provider.store.Patch(p.sid, toolID, M{"status": status, "output": content})
	}
}

func (p *agyTranscriptProjection) appendPlanner(id string, row M, known bool) {
	var ts int64
	add := func(entry M) {
		entry["ts"] = ts
		if p.parent != nil {
			entry["parent"] = *p.parent
		}
		p.provider.store.Add(p.sid, entry)
	}
	if !known {
		ts = providerStamp(row["created_at"])
		if text := S(row, "thinking"); text != "" {
			add(M{"id": id + ":thought", "kind": "thinking", "text": text})
		}
		if text := S(row, "content"); text != "" {
			add(M{"id": id, "kind": "assistant", "text": text})
			if p.parent != nil {
				p.provider.store.Patch(p.sid, *p.parent, M{"progress": providerTruncate(text, 180)})
			}
		}
	}
	for i, call := range providerRows(row["tool_calls"]) {
		toolID := fmt.Sprintf("%s:tool:%d", id, i)
		name, raw := S(call, "name"), call["args"]
		args := providerMap(raw)
		description, agent := describeAgyAgent(name, args, true)
		if alias, found := p.aliases[description]; agent && found {
			toolID = alias
		}
		p.pending = append(p.pending, toolID)
		if known {
			continue
		}
		if p.parent != nil {
			raw = args
			if message := S(args, "Message"); name == "send_message" && message != "" {
				p.provider.store.Patch(p.sid, *p.parent, M{"progress": providerTruncate(message, 180)})
			}
		}
		add(agyToolEntry(toolID, name, name, "running", raw, true, description, agent))
	}
}

func (p *nativeProvider) agyObserveTool(sid string, entry M, raw, output string, r *nativeSession) {
	if p.name != "antigravity" {
		return
	}
	hub := p.agyHub()
	entryID, tool := S(entry, "id"), S(entry, "tool")
	if tool != "Bash" && tool != "PowerShell" && tool != "command" {
		r = nil
	}
	hub.observeTool(sid, entryID, output, raw, "", tool == "Agent", r)
}
func (p *nativeProvider) agyObserveRecords(rec *Record, messages iter.Seq[M]) {
	if p.name != "antigravity" || rec == nil {
		return
	}
	project := agyTranscriptProjection{provider: p, hub: p.agyHub(), sid: S(rec.Info, "id"), aliases: make(map[agyAgentDescription]string)}
	// Match the first existing ACP card for each recorded agent call.
	for _, entry := range slices.Backward(rec.Entries) {
		if S(entry, "tool") == "Agent" {
			project.aliases[agyAgentDescription{S(entry, "title"), S(entry, "detail")}] = S(entry, "id")
		}
	}
	project.projectRootRows(S(rec.Info, "externalId"), messages, nil)
}

func (h *agyLogHub) report(sid, raw string) {
	m := agyReport.FindStringSubmatch(raw)
	if m == nil {
		return
	}
	sender, content := m[1], strings.TrimSpace(m[2])
	key := agyLogKey{sid, sender}
	h.mu.Lock()
	defer h.mu.Unlock()
	background, task := h.tasks[key]
	if h.closed || background.finished != "" || h.reports[key] == content {
		return
	}
	entryID := h.children[key]
	code := agyTaskCode.FindStringSubmatch(content)
	status := "done"
	if task || (entryID == "" && code != nil && strings.Contains(sender, "/")) {
		if code != nil && code[1] != "0" {
			status = "error"
		}
		// Cache the terminal status even if the transcript saw the exit before the live event.
		h.tasks[key] = agyBackgroundTask{finished: status}
	} else if entryID != "" {
		h.reports[key] = content
	}
	stop := h.stops[key]
	if task {
		entryID = background.entryID
		delete(h.stops, key)
		if _, output, ok := strings.Cut(content, "Command output:\n"); ok {
			content = output
		}
	}
	if entryID == "" {
		return
	}
	patch := M{"status": status, "output": providerTruncate(content, 20000)}
	h.p.store.Patch(sid, entryID, patch)
	if background.transcriptEntryID != "" {
		h.p.store.Patch(sid, background.transcriptEntryID, patch)
	}
	if background.live {
		h.publishTaskCountLocked(sid)
	}
	if stop != nil {
		if task {
			stop()
		} else {
			time.AfterFunc(20*time.Second, stop)
		}
	}
}

// Report the presence of a child marker even if the child already has a watcher.
func (h *agyLogHub) linkChild(sid, entryID, output string) bool {
	child, path := agyParseChild(output)
	if child == "" {
		return false
	}
	key := agyLogKey{sid, child}
	h.mu.Lock()
	if h.closed || h.children[key] != "" || len(h.children) > 128 {
		h.mu.Unlock()
		return true
	}
	h.children[key] = entryID
	ctx, stop := context.WithCancel(context.Background())
	h.stops[key] = stop
	h.mu.Unlock()
	h.p.store.Patch(sid, entryID, M{"status": "running"})
	go h.followChild(ctx, sid, entryID, child, path)
	return true
}
func (h *agyLogHub) observeTool(sid, entryID, output, envelope, status string, findChild bool, r *nativeSession) {
	if findChild && h.linkChild(sid, entryID, output+"\n"+envelope) {
		status = ""
	}
	if status != "" {
		h.p.store.Patch(sid, entryID, M{"status": status, "output": providerTruncate(output, 20000)})
	}
	task, path, logOutput := agyParseBackground(output)
	if task == "" && envelope != "" {
		// An envelope-only replay can discover a log without counting as live work.
		task, path, logOutput = agyParseBackground(envelope)
		r = nil
	}
	if task != "" {
		h.startTask(sid, entryID, task, path, logOutput, r)
	}
}
func (h *agyLogHub) startTask(sid, entryID, task, path, output string, r *nativeSession) {
	live := false
	if r != nil {
		h.p.mu.Lock()
		defer h.p.mu.Unlock()
		if h.p.closed || h.p.sessions[sid] != r {
			return
		}
		// ACP can replay old tool updates while loading a session.
		live = r.agyPromptActive.Load()
	}
	key := agyLogKey{sid, task}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	if previous, exists := h.tasks[key]; exists {
		if previous.finished != "" {
			h.p.store.Patch(sid, entryID, M{"status": previous.finished})
			return
		}
		if live && !previous.live {
			if previous.entryID != entryID {
				previous.transcriptEntryID = previous.entryID
			}
			previous.entryID, previous.live = entryID, true
			h.tasks[key] = previous
			h.publishTaskCountLocked(sid)
		}
		if previous.entryID == entryID {
			h.p.store.Patch(sid, entryID, M{"status": "running"})
		}
		return
	}
	h.tasks[key] = agyBackgroundTask{entryID: entryID, live: live}
	ctx, stop := context.WithCancel(context.Background())
	h.stops[key] = stop
	patch := M{"status": "running"}
	if output != "" {
		patch["output"] = providerTruncate(output, 20000)
	}
	h.p.store.Patch(sid, entryID, patch)
	if live {
		h.publishTaskCountLocked(sid)
	}
	if path == "" {
		return
	}
	tail := agyLogTail{size: -1}
	go pollAtInterval(ctx.Done(), 700*time.Millisecond, false, func(bool) bool {
		if raw, err := tail.read(path, 20000, false); err == nil && raw != nil {
			h.mu.Lock()
			if current, exists := h.tasks[key]; exists && current.finished == "" {
				h.p.store.Patch(sid, current.entryID, M{"output": strings.ToValidUTF8(strings.TrimRight(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n"), "�")})
			}
			h.mu.Unlock()
		}
		return true
	})
}

func (h *agyLogHub) publishTaskCountLocked(sid string) {
	count := 0
	for key, task := range h.tasks {
		if task.live && key.sid == sid {
			count++
		}
	}
	h.p.store.Update(sid, M{"backgroundCommandCount": count}, false)
}
func (h *agyLogHub) followChild(ctx context.Context, sid, parent, child, path string) {
	var offset int64
	var rest []byte
	projection := agyTranscriptProjection{provider: h.p, hub: h, sid: sid, parent: &parent}
	seen := map[int64]bool{}
	pollAtInterval(ctx.Done(), 2*time.Second, true, func(initial bool) bool {
		if !initial && h.p.store.infoRecord(sid) == nil {
			return false
		}
		if path == "" {
			path = h.p.transcriptPath(child)
		}
		if path == "" {
			return true
		}
		raw, err := readAgyLog(path, 8<<20, func(info os.FileInfo) (int64, bool) {
			if info.Size() < offset {
				offset, rest, projection.pending = 0, nil, nil
				seen = map[int64]bool{}
			}
			return offset, info.Size() != offset
		})
		if err != nil || raw == nil {
			return true
		}
		offset += int64(len(raw))
		raw = append(rest, raw...)
		complete := completeLogLines(raw)
		rest = raw[len(complete):]
		for row := range agyLogRows(complete) {
			step := int64(N(row, "step_index"))
			if seen[step] {
				continue
			}
			seen[step] = true
			projection.project(fmt.Sprintf("agyc:%s:%d", child, step), row, false)
		}
		return true
	})
}
func (p *nativeProvider) agyBackgroundEntry(sid, id string) bool {
	p.mu.Lock()
	hub := p.agyLogs
	p.mu.Unlock()
	if hub == nil {
		return false
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	for key, entry := range hub.tasks {
		if key.sid == sid && entry.finished == "" && entry.entryID == id {
			return true
		}
	}
	return false
}

func (p *nativeProvider) watchAgyRoot(sid, external string) {
	if p.name != "antigravity" || external == "" {
		return
	}
	hub := p.agyHub()
	key := agyLogKey{sid, "root:" + external}
	hub.mu.Lock()
	if hub.closed || hub.stops[key] != nil {
		hub.mu.Unlock()
		return
	}
	ctx, stop := context.WithCancel(context.Background())
	hub.stops[key] = stop
	hub.mu.Unlock()
	tail := agyLogTail{size: -1}
	go pollAtInterval(ctx.Done(), 2*time.Second, true, func(bool) bool {
		rec := p.store.Get(sid)
		if rec == nil {
			return false
		}
		path := p.transcriptPath(external)
		if path == "" {
			return true
		}
		const limit = 8 << 20
		if raw, err := tail.read(path, limit, true); err == nil && raw != nil {
			if tail.size > limit {
				raw = afterFirstLogLine(raw)
			}
			p.agyObserveRecords(rec, agyLogRows(raw))
		}
		return true
	})
}
