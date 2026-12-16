package host

import (
	"context"
	"errors"
	"strconv"
	"strings"
)

func (p *nativeProvider) addCodexInlineQuestions(sid string, item M, parent string) {
	questions := providerRows(item["questions"])
	id := S(item, "id")
	if len(questions) == 0 || p.hasEntry(sid, "ask-"+id) {
		return
	}
	rows := make([]M, 0, len(questions))
	for i, question := range questions {
		options := []M{}
		for _, option := range providerAnswerList(question["options"]) {
			options = append(options, M{"label": option, "description": ""})
		}
		rows = append(rows, M{"id": strconv.Itoa(i), "header": "", "question": S(question, "title"), "options": options, "multiSelect": false, "allowOther": true})
	}
	entry := M{"id": "ask-" + id, "kind": "question", "requestId": "async:" + id, "status": "pending", "questions": rows}
	if at := N(item, "startedAtMs"); at > 0 {
		entry["ts"] = at
	}
	if parent != "" {
		entry["parent"] = parent
	}
	p.store.Add(sid, entry)
}

func (p *nativeProvider) respondCodexInlineQuestion(ctx context.Context, rec *Record, body M) error {
	sid, requestID := S(rec.Info, "id"), S(body, "requestId")
	var entry M
	for _, row := range rec.Entries {
		if S(row, "requestId") == requestID && S(row, "kind") == "question" {
			entry = row
			break
		}
	}
	if entry == nil || S(entry, "status") != "pending" {
		return errors.New("This question is already resolved")
	}
	answers := providerMap(body["answers"])
	text := formatProviderAnswer(providerRows(entry["questions"]), answers, false)
	if text == "" {
		return errors.New("Please answer the question")
	}
	if !p.store.claimCodexInlineQuestion(sid, requestID, answers) {
		return errors.New("This question is already resolved")
	}
	if _, err := p.Do(ctx, "send", rec, M{"text": text}); err != nil {
		p.store.Patch(sid, S(entry, "id"), M{"status": "pending", "answers": nil})
		return err
	}
	return nil
}

func (s *Store) claimCodexInlineQuestion(sid, requestID string, answers M) bool {
	return s.updatePendingCodexInlineQuestions(sid,
		func(_ int, entry M) bool { return S(entry, "requestId") == requestID },
		func(entry M) {
			entry["status"] = "resolved"
			entry["answers"] = clone(answers)
		}, true)
}

func codexInlineQuestionSource(entry M, parent string) string {
	if S(entry, "parent") != parent {
		return ""
	}
	source, ok := strings.CutPrefix(S(entry, "requestId"), "async:")
	if !ok {
		return ""
	}
	return source
}

// An async question may be the last item of a completed turn and remain actionable.
func codexInlineQuestionContinuation(item M) bool {
	if S(item, "id") == "" {
		return false
	}
	switch S(item, "type") {
	case "userMessage", "steeringUserMessage":
		return true
	case "agentMessage":
		phase := S(item, "phase")
		return (phase == "final_answer" || phase == "") && (strings.TrimSpace(S(item, "text")) != "" ||
			strings.TrimSpace(providerText(item["content"])) != "" || len(providerRows(item["questions"])) != 0)
	}
	return false
}

func (s *Store) retireCodexInlineQuestionsFromHistory(sid, parent string, completedItems []M) {
	boundary := len(completedItems) - 1
	for boundary >= 0 && !codexInlineQuestionContinuation(completedItems[boundary]) {
		boundary--
	}
	if boundary <= 0 {
		return
	}
	// History order is authoritative even when several items share a turn timestamp.
	older := make(map[string]bool, boundary)
	for _, item := range completedItems[:boundary] {
		if id := S(item, "id"); id != "" {
			older[id] = true
		}
	}
	for _, item := range completedItems[boundary:] {
		delete(older, S(item, "id"))
	}
	s.updatePendingCodexInlineQuestions(sid, func(_ int, entry M) bool {
		return older[codexInlineQuestionSource(entry, parent)]
	}, cancelCodexInlineQuestion, false)
}

func (s *Store) retireCodexInlineQuestionsBeforeItem(sid, parent string, item M) {
	id := S(item, "id")
	if !codexInlineQuestionContinuation(item) {
		return
	}
	at := N(item, "startedAtMs")
	editStoredRecord(s, sid, false, func(record *Record) bool {
		// For grouped agents, only per-thread history establishes the order of a question and reply.
		if parent != "" && len(providerAnswerList(record.entry(parent)["codexAgentThreadIds"])) > 1 {
			return false
		}
		boundary := record.entryIndex(id)
		if boundary < 0 && parent == "" && (S(item, "type") == "userMessage" || S(item, "type") == "steeringUserMessage") {
			if client := codexClientMessageID(item); client != "" {
				boundary = record.entryIndex(client)
			}
		}
		return s.updatePendingCodexInlineQuestionsLocked(sid, record, func(position int, entry M) bool {
			source := codexInlineQuestionSource(entry, parent)
			if source == "" || source == id {
				return false
			}
			if boundary < 0 {
				return at > 0 && N(entry, "ts") < at
			}
			if sourcePosition := record.entryIndex(source); sourcePosition >= 0 {
				position = sourcePosition
			}
			return position < boundary
		}, cancelCodexInlineQuestion, false)
	})
}

func cancelCodexInlineQuestion(entry M) {
	entry["status"] = "cancelled"
}

func (s *Store) updatePendingCodexInlineQuestions(sid string, matches func(int, M) bool, update func(M), firstOnly bool) bool {
	return editStoredRecord(s, sid, false, func(record *Record) bool {
		return s.updatePendingCodexInlineQuestionsLocked(sid, record, matches, update, firstOnly)
	})
}

func (s *Store) updatePendingCodexInlineQuestionsLocked(sid string, record *Record, matches func(int, M) bool, update func(M), firstOnly bool) bool {
	if s.closed {
		return false
	}
	updated := false
	for position, entry := range record.Entries {
		if S(entry, "kind") == "question" && S(entry, "status") == "pending" && matches(position, entry) {
			update(entry)
			s.dirty[sid] = true
			s.emitLocked(M{"type": "entry", "sessionId": sid, "entry": entry})
			updated = true
			if firstOnly {
				break
			}
		}
	}
	return updated
}

func (s *Store) codexPending(sid string) float64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if record := s.records[sid]; record != nil {
		return N(record.Info, "pending")
	}
	return 0
}
