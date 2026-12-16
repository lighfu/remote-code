package host

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestTranscriptWindowUsesFullDigestsForDuplicates(t *testing.T) {
	const first = `{"type":"user","uuid":"same","message":{"content":"first"}}`
	const changed = `{"type":"user","uuid":"same","message":{"content":"edited"}}`
	data := first + "\n" + first + "\n" + changed + "\n"
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	rows, recent, err := readTranscriptWindow(file, 0, int64(len(data)), false)
	if err != nil || len(rows) != 3 || len(recent) != 2 {
		t.Fatalf("read %d rows and %d distinct hashes: %v", len(rows), len(recent), err)
	}
	var seen transcriptSeen
	seen.merge(recent)
	if S(rows[0], "_transcript_hash") != fileDigest([]byte(first)) || !seen.contains(clone(rows[0])) {
		t.Fatal("transcript marker changed during JSON cloning")
	}
	seen = transcriptSeen{pending: transcriptHashes{sha256.Sum256([]byte(first)): true}}
	if !seen.contains(rows[1]) || seen.contains(rows[2]) {
		t.Fatal("an edited row was treated as an exact repeat")
	}
	other := sha256.Sum256([]byte(first))
	other[len(other)-1] ^= 1
	seen = transcriptSeen{base: []transcriptDigest{other}}
	if seen.contains(rows[0]) {
		t.Fatal("duplicate detection ignored the end of the digest")
	}
}

func syntheticTranscriptDigest(i int) transcriptDigest {
	var key [8]byte
	binary.LittleEndian.PutUint64(key[:], uint64(i))
	return sha256.Sum256(key[:])
}

func syntheticTranscriptHashes(first, end int) transcriptHashes {
	hashes := transcriptHashes{}
	for i := first; i < end; i++ {
		hashes[syntheticTranscriptDigest(i)] = true
	}
	return hashes
}

func TestTranscriptSeenPacksAndBuffersAppends(t *testing.T) {
	var seen transcriptSeen
	seen.merge(syntheticTranscriptHashes(0, 512))
	if len(seen.base) != 512 || seen.pending != nil {
		t.Fatal("initial window was not packed")
	}
	base := &seen.base[0]
	seen.merge(syntheticTranscriptHashes(500, 513))
	seen.merge(syntheticTranscriptHashes(510, 513))
	if seen.size() != 513 || len(seen.pending) != 1 || &seen.base[0] != base || !seen.has(syntheticTranscriptDigest(512)) {
		t.Fatal("append rebuilt the base or counted a duplicate")
	}
	seen.merge(syntheticTranscriptHashes(511, 1024))
	if len(seen.base) != 1024 || seen.pending != nil || seen.has(syntheticTranscriptDigest(1024)) {
		t.Fatal("incorrect membership after repacking")
	}
	for i := range 1024 {
		if !seen.has(syntheticTranscriptDigest(i)) {
			t.Fatalf("missing digest %d", i)
		}
	}
}

func TestTranscriptSeenOverflowKeepsOnlyLatestWindow(t *testing.T) {
	var seen transcriptSeen
	seen.merge(syntheticTranscriptHashes(0, transcriptSeenLimit))
	seen.merge(syntheticTranscriptHashes(10, 20))
	if seen.size() != transcriptSeenLimit {
		t.Fatal("repeated hashes triggered an early reset")
	}
	seen.merge(syntheticTranscriptHashes(transcriptSeenLimit-1, transcriptSeenLimit+1))
	if seen.size() != 2 || !seen.has(syntheticTranscriptDigest(transcriptSeenLimit-1)) || !seen.has(syntheticTranscriptDigest(transcriptSeenLimit)) {
		t.Fatal("overflow did not preserve the whole recent window")
	}
	seen.merge(syntheticTranscriptHashes(0, transcriptSeenLimit+1))
	if seen.size() != transcriptSeenLimit+1 {
		t.Fatal("oversized window was truncated")
	}
	seen.merge(syntheticTranscriptHashes(2, 3))
	if seen.size() != 1 || !seen.has(syntheticTranscriptDigest(2)) {
		t.Fatal("oversized previous window was not replaced")
	}
}

func BenchmarkTranscriptSeen(b *testing.B) {
	for _, count := range []int{6000, transcriptSeenLimit} {
		for _, mode := range []string{"map", "packed"} {
			b.Run(fmt.Sprintf("%d/%s", count, mode), func(b *testing.B) {
				// Measure both temporary allocations and live bytes per idle
				// cursor, averaging across maps with different random seeds.
				var retained [32]transcriptSeen
				var before, after runtime.MemStats
				runtime.GC()
				runtime.ReadMemStats(&before)
				var n int
				for b.Loop() {
					recent := syntheticTranscriptHashes(0, count)
					var seen transcriptSeen
					if mode == "packed" {
						seen.merge(recent)
					} else {
						seen.pending = recent
					}
					retained[n%len(retained)] = seen
					n++
				}
				runtime.GC()
				runtime.ReadMemStats(&after)
				runtime.KeepAlive(retained)
				b.ReportMetric(float64(after.HeapAlloc-before.HeapAlloc)/float64(min(n, len(retained))), "live-B/cursor")
			})
		}
	}
}

func TestClaudeTranscriptCursorFallsBackOnRepeatedIDs(t *testing.T) {
	rows := []M{
		{"type": "user", "uuid": "prompt"},
		{"type": "assistant", "uuid": "answer", "parentUuid": "prompt", "message": M{"id": "response"}},
	}
	cursor, _ := claudeTranscriptBranch(rows, claudeTranscriptCursor{})
	for _, row := range []M{
		{"type": "user", "uuid": "prompt", "parentUuid": "answer"},
		{"type": "assistant", "uuid": "next", "parentUuid": "answer", "message": M{"id": "response"}},
		{"type": "user", "uuid": "next", "parentUuid": "prompt"},
	} {
		if _, chain := claudeTranscriptBranch([]M{row}, cursor); chain != nil {
			t.Fatalf("expected replay for repeated ID or rewind: %v", row)
		}
	}
	next := M{"type": "user", "uuid": "next", "parentUuid": "answer"}
	if updated, chain := claudeTranscriptBranch([]M{next}, cursor); updated.head != "next" || !chain["answer"] {
		t.Fatal("rejected branches prevented a valid append")
	}
	// Simulate a false positive in the cursor. The full replay remains exact.
	cursor, _ = claudeTranscriptBranch(rows, claudeTranscriptCursor{})
	cursor.rowIDs[transcriptIDKey("next")] = true
	if _, chain := claudeTranscriptBranch([]M{next}, cursor); chain != nil {
		t.Fatal("possible ID collision did not request a replay")
	}
	if _, chain := claudeTranscriptBranch(append(rows, next), claudeTranscriptCursor{}); !chain["next"] || !chain["answer"] || !chain["prompt"] {
		t.Fatal("full replay lost a transcript ancestor")
	}
}
