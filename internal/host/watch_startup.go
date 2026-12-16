package host

import (
	stdmaps "maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// An unchanged watch needs only the two file stamps and the bridge cursor.
// Keep the larger deduplication index separate until the first append.
type claudeWatchHint struct {
	Session, Log startupFileStamp
	Offset       int64
	BridgeID     string
	Detached     time.Time
}

func (h *claudeWatchHint) watch(info os.FileInfo) claudeBridgeWatch {
	return claudeBridgeWatch{file: info, offset: h.Offset, id: h.BridgeID, detached: h.Detached}
}

type claudeWatchIndex struct {
	Log              startupFileStamp
	Head             string
	Rows, Assistants []uint64
	Digests          []byte
}

func resumableClaudeWatch(info M) bool {
	return S(info, "provider") == "claude" && S(info, "externalId") != "" && S(info, "status") == "idle" &&
		B(info, "watching") && !B(info, "live") && !B(info, "archived") && S(info, "agentParentId") == "" &&
		!B(info, "historyImportPending") && !B(info, "agentSourceActive")
}

func (p *nativeProvider) watchSessionStamp(id string) (startupFileStamp, bool) {
	s := p.store
	s.mu.RLock()
	file := s.watchFiles[id]
	clean := file != nil && !s.dirty[id] && s.records[id] != nil && resumableClaudeWatch(s.records[id].Info)
	s.mu.RUnlock()
	if !clean || !s.deferredFileValid(id, file) {
		return startupFileStamp{}, false
	}
	return stampStartupFile(filepath.Join(s.directory, id+".json"), file)
}

// Save only after Store.Close has committed all pending edits and overlays.
// A changed session or an unconfirmed cursor will be replayed normally.
func (p *nativeProvider) saveClaudeWatches() {
	if p.data == "" {
		return
	}
	p.transcriptMu.Lock()
	defer p.transcriptMu.Unlock()
	for key, state := range p.transcripts {
		id, path, ok := strings.Cut(key, "\x00")
		w := state.bridge
		if !ok || w.file == nil || !sameStartupFile(w.file, state.file) {
			continue
		}
		session, ok := p.watchSessionStamp(id)
		if !ok || state.resume != nil && session == state.resume.Session {
			continue
		}
		rec := p.store.infoRecord(id)
		if rec == nil || p.transcriptPath(S(rec.Info, "externalId")) != path {
			continue
		}
		log, ok := stampStartupFile(path, w.file)
		if !ok {
			continue
		}
		if state.resume == nil && w.offset == log.Size && state.claude.head != "" && state.seen.size() <= transcriptSeenLimit {
			index := claudeWatchIndex{Log: log, Head: state.claude.head, Rows: slices.Collect(stdmaps.Keys(state.claude.rowIDs)), Assistants: slices.Collect(stdmaps.Keys(state.claude.assistantIDs))}
			index.Digests = make([]byte, 0, state.seen.size()*len(transcriptDigest{}))
			for _, hash := range state.seen.base {
				index.Digests = append(index.Digests, hash[:]...)
			}
			for hash := range state.seen.pending {
				index.Digests = append(index.Digests, hash[:]...)
			}
			saveStartupCache(p.data, "watch-index", id, index)
		}
		saveStartupCache(p.data, "watch", id, claudeWatchHint{
			Session: session, Log: log, Offset: w.offset, BridgeID: w.id, Detached: w.detached,
		})
	}
}

func (p *nativeProvider) restoreClaudeWatch(rec *Record, path string, info os.FileInfo) *claudeWatchHint {
	id := S(rec.Info, "id")
	var hint claudeWatchHint
	if !resumableClaudeWatch(rec.Info) || !loadStartupCache(p.data, "watch", id, &hint) || hint.Offset < 0 || hint.Offset > hint.Log.Size ||
		hint.BridgeID != "" && !claudeBridgeName.MatchString(hint.BridgeID) {
		return nil
	}
	session, ok := p.watchSessionStamp(id)
	if !ok || session != hint.Session || !matchStartupPrefix(path, info, hint.Log) {
		return nil
	}
	return &hint
}

func (p *nativeProvider) loadWatchIndex(id string, log startupFileStamp) (transcriptReadState, bool) {
	var index claudeWatchIndex
	var state transcriptReadState
	const n = len(transcriptDigest{})
	if !loadStartupCache(p.data, "watch-index", id, &index) || index.Log != log || index.Head == "" || len(index.Digests) == 0 ||
		len(index.Digests)%n != 0 || len(index.Digests)/n > transcriptSeenLimit {
		return state, false
	}
	state.claude = claudeTranscriptCursor{head: index.Head, rowIDs: transcriptIDs{}, assistantIDs: transcriptIDs{}}
	for _, v := range index.Rows {
		state.claude.rowIDs[v] = true
	}
	for _, v := range index.Assistants {
		state.claude.assistantIDs[v] = true
	}
	state.seen.base = make([]transcriptDigest, len(index.Digests)/n)
	for i := range state.seen.base {
		state.seen.base[i] = transcriptDigest(index.Digests[i*n:])
	}
	slices.SortFunc(state.seen.base, compareTranscriptDigest)
	return state, true
}
