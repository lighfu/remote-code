package host

import (
	"bufio"
	"cmp"
	"encoding/json"
	"io"
	"iter"
	stdmaps "maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	claudeWorkflowMaxRuns      = 64
	claudeWorkflowMaxWorkers   = 1024
	claudeWorkflowDirEntries   = 512
	claudeWorkflowSummaryBytes = 1 << 20
	claudeWorkflowJournalBytes = 4 << 20
	claudeWorkflowReadBudget   = 16 << 20
	claudeWorkflowLineBytes    = 512 << 10
	claudeWorkflowActiveAge    = 6 * time.Hour
)

var claudeWorkflowRunID = regexp.MustCompile(`^wf_[A-Za-z0-9][A-Za-z0-9_-]{0,92}$`)

type claudeWorkflowRun struct {
	ID, TaskID, Name, Status, Summary string
	StartedAt                         int64
	AgentCount                        int
	Phases                            []claudeWorkflowPhase
	Workers                           []claudeWorkflowWorker
}

type claudeWorkflowPhase struct {
	Title  string `json:"title"`
	Detail string `json:"detail"`
}

type claudeWorkflowWorker struct {
	ID, Label, Phase, Status, Output string
	Detail, Progress                 string
	ActivityAt                       int64
	Usage                            *claudeWorkflowUsage
}

type claudeWorkflowFiles struct {
	id      string
	summary string
	journal string
	started time.Time
	updated time.Time
}

type claudeWorkflowSummary struct {
	ID         string                `json:"runId"`
	TaskID     string                `json:"taskId"`
	Name       string                `json:"workflowName"`
	Status     string                `json:"status"`
	StartTime  json.RawMessage       `json:"startTime"`
	Timestamp  json.RawMessage       `json:"timestamp"`
	Summary    json.RawMessage       `json:"summary"`
	Result     json.RawMessage       `json:"result"`
	Error      json.RawMessage       `json:"error"`
	AgentCount int                   `json:"agentCount"`
	Phases     []claudeWorkflowPhase `json:"phases"`
}

type claudeWorkflowEvent struct {
	Type      string          `json:"type"`
	Name      string          `json:"workflowName"`
	TaskID    string          `json:"taskId"`
	StartTime json.RawMessage `json:"startTime"`
	Timestamp json.RawMessage `json:"timestamp"`
	TS        json.RawMessage `json:"ts"`
	AgentID   string          `json:"agentId"`
	Key       string          `json:"key"`
	Label     string          `json:"label"`
	Phase     string          `json:"phase"`
	Result    json.RawMessage `json:"result"`
	Error     json.RawMessage `json:"error"`
}

// Claude journals are read only when the workflow view requests them. All paths
// below are relative to the session directory and constrained by os.Root.
func readClaudeWorkflowRuns(sessionDir string) []claudeWorkflowRun {
	root, err := os.OpenRoot(sessionDir)
	if err != nil {
		return nil
	}
	defer root.Close()
	files := make(map[string]claudeWorkflowFiles)
	for _, entry := range claudeWorkflowReadDir(root, "workflows") {
		name := entry.Name()
		id, ok := strings.CutSuffix(name, ".json")
		if !ok || !claudeWorkflowRunID.MatchString(id) || !entry.Type().IsRegular() {
			continue
		}
		if info, err := entry.Info(); err == nil && info.Mode().IsRegular() {
			files[id] = claudeWorkflowFiles{id: id, summary: filepath.Join("workflows", name), updated: info.ModTime()}
		}
	}
	journalDir := filepath.Join("subagents", "workflows")
	for _, entry := range claudeWorkflowReadDir(root, journalDir) {
		id := entry.Name()
		if !entry.IsDir() || !claudeWorkflowRunID.MatchString(id) {
			continue
		}
		journal := claudeWorkflowAgentJournal(id)
		if info := claudeWorkflowLogInfo(root, journal); info != nil {
			file := files[id]
			file.id, file.journal = id, journal
			if dir, err := entry.Info(); err == nil {
				file.started = dir.ModTime()
			}
			if info.ModTime().After(file.updated) {
				file.updated = info.ModTime()
			}
			files[id] = file
		}
	}
	ordered := slices.Collect(stdmaps.Values(files))
	slices.SortFunc(ordered, func(a, b claudeWorkflowFiles) int {
		return cmp.Or(b.updated.Compare(a.updated), strings.Compare(a.id, b.id))
	})
	budget, now := int64(claudeWorkflowReadBudget), time.Now()
	runs := make([]claudeWorkflowRun, 0, min(len(ordered), claudeWorkflowMaxRuns))
	for _, file := range ordered[:min(len(ordered), claudeWorkflowMaxRuns)] {
		if budget <= 0 {
			break
		}
		if run, ok := readClaudeWorkflowRun(root, file, now.Sub(file.updated) <= claudeWorkflowActiveAge, &budget); ok {
			runs = append(runs, run)
		}
	}
	return runs
}

func claudeWorkflowReadDir(root *os.Root, path string) []os.DirEntry {
	if info, err := root.Stat(path); err != nil || !info.IsDir() {
		return nil
	}
	dir, err := root.Open(path)
	if err != nil {
		return nil
	}
	defer dir.Close()
	entries, _ := dir.ReadDir(claudeWorkflowDirEntries)
	return entries
}

func claudeWorkflowLogInfo(root *os.Root, path string) os.FileInfo {
	if path == "" {
		return nil
	}
	info, err := root.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	return info
}

func claudeWorkflowLogInfoAt(sessionDir, path string) os.FileInfo {
	root, err := os.OpenRoot(sessionDir)
	if err != nil {
		return nil
	}
	defer root.Close()
	return claudeWorkflowLogInfo(root, path)
}

func claudeWorkflowOpen(root *os.Root, path string) (*os.File, os.FileInfo, error) {
	if claudeWorkflowLogInfo(root, path) == nil {
		return nil, nil, os.ErrNotExist
	}
	file, err := root.Open(path)
	if err != nil {
		return nil, nil, os.ErrNotExist
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil, nil, os.ErrNotExist
	}
	return file, info, nil
}

func openClaudeWorkflowLog(sessionDir, path string) (*os.File, os.FileInfo, error) {
	if path == "" {
		return nil, nil, os.ErrNotExist
	}
	root, err := os.OpenRoot(sessionDir)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	return claudeWorkflowOpen(root, path)
}

func readClaudeWorkflowRun(root *os.Root, files claudeWorkflowFiles, recent bool, budget *int64) (claudeWorkflowRun, bool) {
	run := claudeWorkflowRun{ID: files.id, Status: "unknown"}
	hasSummary := readClaudeWorkflowFile(root, files.summary, budget, claudeWorkflowSummaryBytes, false, func(input io.Reader, _ bool) bool {
		summary, err := decodeJSON[claudeWorkflowSummary](io.ReadAll(input))
		if err != nil || summary.ID != files.id {
			return false
		}
		run.TaskID = providerTruncate(summary.TaskID, 160)
		run.Name = providerTruncate(summary.Name, 240)
		run.Status = claudeWorkflowStatus(summary.Status)
		run.StartedAt = claudeWorkflowTimestamp(summary.StartTime, summary.Timestamp)
		run.Summary = claudeWorkflowText(summary.Summary, summary.Result, summary.Error)
		run.AgentCount = max(0, summary.AgentCount)
		for _, phase := range summary.Phases[:min(len(summary.Phases), claudeWorkflowMaxWorkers)] {
			if phase.Title != "" {
				run.Phases = append(run.Phases, claudeWorkflowPhase{providerTruncate(phase.Title, 240), providerTruncate(phase.Detail, 2000)})
			}
		}
		return true
	})
	hasJournal := readClaudeWorkflowFile(root, files.journal, budget, claudeWorkflowJournalBytes, true, func(input io.Reader, truncated bool) bool {
		recent = recent && !truncated // The missing tail could have recorded an exit.
		return readClaudeWorkflowEvents(input, &run)
	})
	if run.StartedAt == 0 && !files.started.IsZero() {
		// Journal rows have no timestamp. The run directory was written when its journal was created.
		run.StartedAt = files.started.UnixMilli()
	}
	if !recent && run.Status == "running" {
		run.Status = "unknown"
	}
	for i := range run.Workers {
		worker := &run.Workers[i]
		if worker.Status != "running" {
			continue
		}
		switch {
		case run.Status == "cancelled":
			worker.Status = "cancelled"
		case !recent || run.Status == "done" || run.Status == "error":
			worker.Status = "unknown"
		case run.Status == "unknown":
			run.Status = "running"
		}
	}
	run.AgentCount = max(run.AgentCount, len(run.Workers))
	return run, hasSummary || hasJournal
}

func readClaudeWorkflowFile(root *os.Root, path string, budget *int64, maximum int64, allowPartial bool, read func(io.Reader, bool) bool) bool {
	file, info, _ := claudeWorkflowOpen(root, path)
	if file == nil {
		return false
	}
	defer file.Close()
	limit := min(*budget, maximum)
	truncated := info.Size() > limit
	if limit <= 0 || truncated && !allowPartial {
		return false
	}
	input := &io.LimitedReader{R: file, N: limit}
	loaded := read(input, truncated)
	*budget -= limit - input.N
	return loaded
}

func readClaudeWorkflowEvents(input io.Reader, run *claudeWorkflowRun) bool {
	byID, byKey := map[string]int{}, map[string]int{}
	sawEvent := false
	for line := range claudeWorkflowLines(input) {
		event, err := decodeJSON[claudeWorkflowEvent](line, nil)
		if err != nil {
			continue
		}
		switch event.Type {
		case "launched", "started", "result", "failed", "cancelled", "canceled", "killed":
		default:
			continue
		}
		sawEvent = true
		if run.StartedAt == 0 {
			run.StartedAt = claudeWorkflowTimestamp(event.StartTime, event.Timestamp, event.TS)
		}
		if event.Type == "launched" {
			if run.Name == "" {
				run.Name = providerTruncate(event.Name, 240)
			}
			if run.TaskID == "" {
				run.TaskID = providerTruncate(event.TaskID, 160)
			}
			continue
		}
		if event.AgentID == "" && event.Key == "" || len(event.AgentID) > 160 || len(event.Key) > 240 {
			continue
		}
		index, exists := byID[event.AgentID]
		if !exists && event.Key != "" {
			index, exists = byKey[event.Key]
			if exists && event.AgentID != "" && run.Workers[index].ID != "key:"+event.Key {
				exists = false // Separate agents can reuse a workflow key.
			}
		}
		if !exists {
			if len(run.Workers) >= claudeWorkflowMaxWorkers {
				continue
			}
			index = len(run.Workers)
			run.Workers = append(run.Workers, claudeWorkflowWorker{ID: "key:" + event.Key, Status: "unknown"})
		}
		worker := &run.Workers[index]
		if event.AgentID != "" {
			worker.ID = event.AgentID
			byID[event.AgentID] = index
		}
		if event.Key != "" {
			byKey[event.Key] = index
		}
		if event.Label != "" || worker.Label == "" {
			worker.Label = providerTruncate(cmp.Or(event.Label, event.Key), 240)
		}
		if event.Phase != "" {
			worker.Phase = providerTruncate(event.Phase, 240)
		}
		if stamp := claudeWorkflowTimestamp(event.Timestamp, event.TS); stamp > worker.ActivityAt {
			worker.ActivityAt = stamp
		}
		if event.Type == "started" {
			if worker.Status == "unknown" {
				worker.Status = "running"
			}
		} else {
			worker.Status = claudeWorkflowStatus(event.Type)
			if output := claudeWorkflowText(event.Result, event.Error); output != "" {
				worker.Output = output
			}
		}
	}
	return sawEvent
}

func claudeWorkflowLines(input io.Reader) iter.Seq[[]byte] {
	return func(yield func([]byte) bool) {
		reader := bufio.NewReaderSize(input, 32<<10)
		for {
			line, _, err := readLogLine(reader, claudeWorkflowLineBytes)
			if err != nil || line != nil && !yield(line) {
				return
			}
		}
	}
}

func claudeWorkflowStatus(status string) string {
	status = strings.ToLower(strings.TrimSpace(status))
	switch status {
	case "succeeded", "result":
		return "done"
	case "started", "pending", "in_progress":
		return "running"
	case "success":
		return "unknown"
	}
	return cmp.Or(claudeTaskStatus(status), "unknown")
}

func claudeWorkflowTimestamp(values ...json.RawMessage) int64 {
	for _, value := range values {
		text := claudeWorkflowRawText(value)
		if stamp, err := strconv.ParseInt(text, 10, 64); err == nil && stamp > 0 {
			if stamp < 1e12 {
				stamp *= 1000
			}
			return stamp
		}
		if stamp, err := time.Parse(time.RFC3339Nano, text); err == nil {
			return stamp.UnixMilli()
		}
	}
	return 0
}

func claudeWorkflowText(values ...json.RawMessage) string {
	for _, value := range values {
		if text := strings.TrimSpace(claudeWorkflowRawText(value)); text != "" {
			return providerTruncate(text, 4000)
		}
	}
	return ""
}

func claudeWorkflowRawText(value json.RawMessage) string {
	var text string
	if json.Unmarshal(value, &text) != nil {
		return string(value)
	}
	return text
}
