package host

import (
	"path/filepath"
	"sort"
)

const (
	claudeWorkflowAgentDetailLimit   = 1_000
	claudeWorkflowAgentActivityLimit = 240
	claudeWorkflowAgentResultLimit   = 1_200
)

func isClaudeWorkflowEntry(entry M) bool {
	return S(entry, "kind") == "tool" && claudeWorkflowTool(S(entry, "tool"))
}

func copyClaudeTextFields(dst, src M, limit int, fields ...string) {
	for _, field := range fields {
		if value := S(src, field); value != "" {
			if limit > 0 {
				value = providerTruncate(value, limit)
			}
			dst[field] = value
		}
	}
}

func updateClaudeWorkflowProgress[T int64 | float64](entry M, progress string, stamp T, limit int) {
	if float64(stamp) > N(entry, "activityAt") || S(entry, "progress") == "" {
		if progress != "" {
			if limit > 0 {
				progress = providerTruncate(progress, limit)
			}
			entry["progress"] = progress
		}
		if stamp > 0 {
			entry["activityAt"] = stamp
		}
	}
}

func updateClaudeWorkflowAgentDetails(entry M, detail, progress string, stamp int64, usage *claudeWorkflowUsage) {
	if detail != "" && S(entry, "detail") == "" {
		entry["detail"] = detail
	}
	if usage != nil {
		entry["agentUsage"] = usage
	}
	updateClaudeWorkflowProgress(entry, progress, stamp, 0)
}

func applyClaudeWorkflowStatus(entry M, status string) {
	if status != "" && status != "unknown" || S(entry, "status") == "" {
		entry["status"] = status
	}
}

func (a *App) claudeWorkflow(sid string) ([]M, error) {
	external, entries, found := a.Store.claudeWorkflowSnapshot(sid)
	if !found {
		return nil, &HTTPError{404, "Claude conversation not found"}
	}
	var runs []claudeWorkflowRun
	if provider, ok := a.Providers["claude"].(*nativeProvider); ok {
		if sessionDir := provider.claudeWorkflowSessionDir(external); sessionDir != "" {
			runs = readClaudeWorkflowRuns(sessionDir)
			provider.claudeWorkflow.enrich(sessionDir, runs, entries)
		}
	}
	return reconcileClaudeWorkflow(entries, runs), nil
}

func (p *nativeProvider) claudeWorkflowSessionDir(external string) string {
	if claudeWorkflowAgentID.MatchString(external) {
		if transcript := p.transcriptPath(external); transcript != "" {
			return filepath.Join(filepath.Dir(transcript), external)
		}
	}
	return ""
}

// Copy only workflow metadata and the prompt and ancestry needed by the view.
func (s *Store) claudeWorkflowSnapshot(sid string) (string, []M, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	record := s.records[sid]
	if record == nil || S(record.Info, "provider") != "claude" {
		return "", nil, false
	}
	entries := make([]M, 0)
	byID := make(map[string]M, len(record.Entries))
	workByID := make(map[string]M)
	included := make(map[string]bool)
	for _, entry := range record.Entries {
		id := S(entry, "id")
		byID[id] = entry
		workflow := isClaudeWorkflowEntry(entry)
		if id == "" || !(workflow || S(entry, "kind") == "user" && S(entry, "parent") == "") {
			continue
		}
		text := claudeStoredTaskNotificationText(entry, nil)
		if text == "" && S(entry, "text") != "" {
			continue
		}
		projected := M{"id": id, "kind": S(entry, "kind"), "ts": N(entry, "ts")}
		copyClaudeTextFields(projected, entry, 0, "parent", "tool", "title", "status", "messageOrigin", "claudeTaskId", "claudeWorkflowRunId")
		if text != "" {
			projected["text"] = providerTruncate(text, 600)
		}
		copyClaudeTextFields(projected, entry, claudeWorkflowAgentActivityLimit, "progress")
		if isClaudeWorkflowAgent(entry) {
			copyClaudeTextFields(projected, entry, claudeWorkflowAgentDetailLimit, "detail")
			copyClaudeTextFields(projected, entry, claudeWorkflowAgentResultLimit, "output")
		} else {
			copyClaudeTextFields(projected, entry, 4_000, "detail", "output")
		}
		for _, field := range []string{"streaming", "ok", "claudeTaskResumed"} {
			if value, ok := entry[field].(bool); ok {
				projected[field] = value
			}
		}
		for _, field := range []string{"activityAt", "claudeTaskStatusAt"} {
			if stamp := N(entry, field); stamp > 0 {
				projected[field] = stamp
			}
		}
		if workflow {
			workByID[id] = projected
		}
		entries = append(entries, projected)
		included[id] = true
	}
	addClaudeWorkflowTimelineActivity(record.Entries, workByID)
	for _, entry := range entries {
		for parent := S(entry, "parent"); parent != "" && !included[parent]; {
			original := byID[parent]
			if original == nil {
				break
			}
			ancestor := S(original, "parent")
			entries = append(entries, M{"id": parent, "kind": "tool", "parent": ancestor})
			included[parent] = true
			parent = ancestor
		}
	}
	return S(record.Info, "externalId"), entries, true
}

// Direct assistant text and tool activity also cover agents whose conversation
// is streamed into the parent's timeline instead of a workflow journal.
func addClaudeWorkflowTimelineActivity(entries []M, workByID map[string]M) {
	seenActivity := make(map[string]bool)
	for i := len(entries) - 1; i >= 0; i-- {
		entry := entries[i]
		parentID := S(entry, "parent")
		parent := workByID[parentID]
		if parent == nil {
			continue
		}
		activity := ""
		stamp := N(entry, "ts")
		switch S(entry, "kind") {
		case "assistant":
			activity = S(entry, "text")
			if activity != "" && !seenActivity[parentID] && S(parent, "status") == "done" && S(parent, "output") == "" && !B(entry, "streaming") {
				parent["output"] = providerTruncate(activity, claudeWorkflowAgentResultLimit)
			}
		case "tool":
			description := S(entry, "text")
			if isClaudeWorkflowEntry(entry) {
				description = S(entry, "title")
			}
			activity = claudeWorkflowToolActivity(S(entry, "tool"), description, S(entry, "path"))
		}
		if activity != "" {
			seenActivity[parentID] = true
			updateClaudeWorkflowProgress(parent, activity, stamp, claudeWorkflowAgentActivityLimit)
		}
	}
}

func reconcileClaudeWorkflow(entries []M, runs []claudeWorkflowRun) []M {
	workflowByRun, workflowByTask, agentByTask := map[string]M{}, map[string]M{}, map[string]M{}
	for _, entry := range entries {
		if S(entry, "tool") == "Workflow" {
			if run := S(entry, "claudeWorkflowRunId"); run != "" {
				workflowByRun[run] = entry
			} else if task := S(entry, "claudeTaskId"); task != "" {
				workflowByTask[task] = entry
			}
		} else if task := S(entry, "claudeTaskId"); task != "" {
			agentByTask[task] = entry
		}
	}
	for _, run := range runs {
		prefix := claudeWorkflowEntryPrefix + run.ID
		root := workflowByRun[run.ID]
		if root == nil && run.TaskID != "" {
			root = workflowByTask[run.TaskID]
			delete(workflowByTask, run.TaskID)
		}
		if root == nil {
			root = M{"id": prefix, "kind": "tool", "tool": "Workflow", "ts": run.StartedAt}
			entries = append(entries, root)
		}
		if run.Name != "" {
			root["title"] = providerTruncate(run.Name, 200)
		}
		applyClaudeWorkflowStatus(root, run.Status)
		if run.Summary != "" {
			root["output"] = providerTruncate(run.Summary, 4_000)
		}
		rootID := S(root, "id")
		type workflowPhaseProjection struct {
			entry  M
			states claudeWorkflowPhaseStates
		}
		phases := make(map[string]*workflowPhaseProjection)
		phaseFor := func(name string) *workflowPhaseProjection {
			phase := phases[name]
			if phase == nil {
				entry := M{"id": prefix + ":phase:" + name, "kind": "tool", "tool": "WorkflowPhase", "parent": rootID, "title": name, "ts": run.StartedAt}
				phase = &workflowPhaseProjection{entry: entry}
				phases[name] = phase
				entries = append(entries, phase.entry)
			}
			return phase
		}
		for _, phase := range run.Phases {
			if phase.Title == "" || phases[phase.Title] != nil {
				continue
			}
			phaseFor(phase.Title).entry["detail"] = providerTruncate(phase.Detail, 4_000)
		}
		for _, worker := range run.Workers {
			parent := rootID
			var phase *workflowPhaseProjection
			if worker.Phase != "" {
				phase = phaseFor(worker.Phase)
				parent = S(phase.entry, "id")
			}
			entry := agentByTask[worker.ID]
			if entry == nil {
				entry = M{"id": prefix + claudeWorkflowEntryAgent + worker.ID, "kind": "tool", "tool": "Agent", "ts": run.StartedAt}
				entries = append(entries, entry)
			}
			if existing := S(entry, "parent"); existing == "" || existing == rootID {
				entry["parent"] = parent
			}
			if worker.Label != "" {
				entry["title"] = worker.Label
			}
			entry["claudeWorkflowRunId"] = run.ID
			if claudeWorkflowAgentID.MatchString(worker.ID) {
				entry["claudeWorkflowAgentId"] = worker.ID
			}
			applyClaudeWorkflowStatus(entry, worker.Status)
			if phase != nil && S(entry, "parent") == parent {
				phase.states |= claudeWorkflowPhaseState(S(entry, "status"))
			}
			updateClaudeWorkflowAgentDetails(entry, worker.Detail, worker.Progress, worker.ActivityAt, worker.Usage)
			if worker.Output != "" {
				entry["output"] = providerTruncate(worker.Output, claudeWorkflowAgentResultLimit)
			}
		}
		for _, phase := range phases {
			if status := phase.states.status(claudeTaskFinished(S(root, "status"))); status != "" {
				phase.entry["status"] = status
			}
		}
	}
	// On-disk runs outside the stored timeline still group under the closest preceding prompt.
	sort.SliceStable(entries, func(i, j int) bool { return N(entries[i], "ts") < N(entries[j], "ts") })
	return entries
}

type claudeWorkflowPhaseStates uint8

const (
	claudePhaseRunning claudeWorkflowPhaseStates = 1 << iota
	claudePhaseUnknown
	claudePhaseFailed
	claudePhaseCancelled
	claudePhaseDone
)

func claudeWorkflowPhaseState(status string) claudeWorkflowPhaseStates {
	if status != "starting" && claudeAgentActive(status) {
		return claudePhaseRunning
	}
	switch status {
	case "error":
		return claudePhaseFailed
	case "cancelled", "declined":
		return claudePhaseCancelled
	case "done":
		return claudePhaseDone
	default:
		return claudePhaseUnknown
	}
}

func (states claudeWorkflowPhaseStates) status(runFinished bool) string {
	switch {
	case states&claudePhaseRunning != 0:
		return "running"
	case !runFinished || states&claudePhaseUnknown != 0:
		return ""
	case states&claudePhaseFailed != 0:
		return "error"
	case states&claudePhaseCancelled != 0:
		return "cancelled"
	case states == claudePhaseDone:
		return "done"
	default:
		return ""
	}
}
