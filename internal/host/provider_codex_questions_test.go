package host

import "testing"

func TestCodexInlineQuestionHistoryRetiresOnlySupersededQuestions(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	sid := S(store.Create(M{"provider": "codex"}).Info, "id")
	questions := []M{{"title": "Choose", "options": []string{"A", "B"}}}
	old := M{"id": "old", "type": "agentMessage", "phase": "final_answer", "startedAtMs": 10, "questions": questions}
	latest := M{"id": "latest", "type": "plan", "startedAtMs": 10, "questions": questions}
	reply := M{"id": "reply", "type": "agentMessage", "phase": "final_answer", "startedAtMs": 10, "text": "Finished"}
	comment := M{"id": "comment", "type": "agentMessage", "phase": "commentary", "text": "Still working"}
	p.addCodexInlineQuestions(sid, latest, "")
	p.addCodexInlineQuestions(sid, old, "")
	p.addCodexInlineQuestions(sid, M{"id": "child", "questions": questions}, "agent-child")
	store.Add(sid, M{"id": "rpc", "kind": "question", "requestId": "desktop:thread:float64:42", "status": "pending"})

	items := []M{old, reply, latest, comment}
	store.retireCodexInlineQuestionsFromHistory(sid, "", items)
	p.addCodexInlineQuestions(sid, old, "")
	store.retireCodexInlineQuestionsFromHistory(sid, "", items)
	record := store.Get(sid)
	if question := record.entry("ask-old"); S(question, "status") != "cancelled" || question["answers"] != nil || question["choice"] != nil {
		t.Fatalf("historical question was not retired without an answer: %v", question)
	}
	for _, id := range []string{"ask-latest", "ask-child", "rpc"} {
		if question := record.entry(id); S(question, "status") != "pending" {
			t.Fatalf("unrelated or current question was modified: %v", question)
		}
	}
}

func TestCodexInlineQuestionLiveRetiresPriorQuestionButKeepsOwn(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	sid := S(store.Create(M{"provider": "codex"}).Info, "id")
	questions := []M{{"title": "Choose", "options": []string{"A", "B"}}}
	parent := "agent-child"
	p.addCodexInlineQuestions(sid, M{"id": "older", "questions": questions}, parent)
	p.addCodexInlineQuestions(sid, M{"id": "other", "questions": questions}, "agent-other")
	store.Add(sid, M{"id": "current", "kind": "assistant", "parent": parent, "text": "Choose again"})
	current := M{"id": "current", "type": "agentMessage", "text": "Choose again", "questions": questions}
	p.addCodexInlineQuestions(sid, current, parent)
	p.addCodexInlineQuestions(sid, M{"id": "later", "questions": questions}, parent)
	store.retireCodexInlineQuestionsBeforeItem(sid, parent, current)

	record := store.Get(sid)
	if question := record.entry("ask-older"); S(question, "status") != "cancelled" {
		t.Fatalf("earlier child question was not retired: %v", question)
	}
	for _, id := range []string{"ask-current", "ask-later", "ask-other"} {
		if question := record.entry(id); S(question, "status") != "pending" {
			t.Fatalf("question outside the cutoff was modified: %v", question)
		}
	}
}

func TestCodexInlineQuestionGroupedAgentsRequireThreadHistory(t *testing.T) {
	store := providerTestStore(t)
	p := NewProvider("codex", store, t.TempDir()).(*nativeProvider)
	defer p.Close()
	sid := S(store.Create(M{"provider": "codex"}).Info, "id")
	parent := "grouped-agents"
	store.Add(sid, M{"id": parent, "kind": "tool", "tool": "Agent", "codexAgentThreadIds": []string{"first", "second"}})
	question := M{"id": "first-question", "type": "plan", "questions": []M{{"title": "Choose"}}}
	p.addCodexInlineQuestions(sid, question, parent)
	reply := M{"id": "first-reply", "type": "agentMessage", "phase": "final_answer", "text": "Finished"}
	store.Add(sid, M{"id": "first-reply", "kind": "assistant", "parent": parent, "text": "Finished"})
	store.retireCodexInlineQuestionsBeforeItem(sid, parent, reply)
	if status := S(store.Get(sid).entry("ask-first-question"), "status"); status != "pending" {
		t.Fatalf("grouped question was retired without thread order: %q", status)
	}
	store.retireCodexInlineQuestionsFromHistory(sid, parent, []M{question, reply})
	if status := S(store.Get(sid).entry("ask-first-question"), "status"); status != "cancelled" {
		t.Fatalf("grouped question was not retired after thread history confirmed it was old: %q", status)
	}
}
