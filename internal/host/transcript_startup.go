package host

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
)

func appendTranscriptMessage(messages []M, recent transcriptHashes, line []byte, m M) []M {
	hash := sha256.Sum256(line)
	m["_transcript_hash"] = hex.EncodeToString(hash[:])
	recent[hash] = true
	messages = append(messages, m)
	if len(messages) > 6000 {
		clear(messages[:1000])
		messages = messages[1000:]
	}
	return messages
}

// A cold Claude watch needs the whole file for usage and bridge events, but
// only the final window for messages. Publish the cursors only after a full
// pass, leaving the normal readers in charge if the file changes or fails.
func readClaudeStartupWindow(file *os.File, path string, info os.FileInfo) ([]M, transcriptHashes, claudeBridgeWatch, error) {
	size := info.Size()
	start := max(0, size-transcriptWindow)
	fallback := func() ([]M, transcriptHashes, claudeBridgeWatch, error) {
		messages, recent, err := readTranscriptWindow(file, start, size, start > 0)
		return messages, recent, claudeBridgeWatch{}, err
	}
	if path == "" || !info.Mode().IsRegular() {
		return fallback()
	}
	var state *analyticsState
	if _, exists := analyticsFiles.Load(path); !exists {
		state = &analyticsState{}
		state.file = info
	}
	bridge := claudeBridgeWatch{file: info}
	messages, recent, ok := scanClaudeWatch(file, &bridge, state)
	if !ok {
		return fallback()
	}
	if state != nil {
		state.offset = size
		analyticsFiles.LoadOrStore(path, state)
	}
	return messages, recent, bridge, nil
}

// The saved offset is a complete line boundary. Decode only the suffix
// after a restart, including bridge events in the same pass.
func scanClaudeWatch(file *os.File, bridge *claudeBridgeWatch, state *analyticsState) ([]M, transcriptHashes, bool) {
	size := bridge.file.Size()
	start := max(0, size-transcriptWindow)
	offset := bridge.offset
	incremental := offset > 0
	messages := []M{}
	recent := transcriptHashes{}
	reader := bufio.NewReaderSize(io.NewSectionReader(file, offset, size-offset), 64<<10)
	var buffer logLineBuffer
	for offset < size {
		// readTranscriptWindow always discards the first token in a partial
		// window, even if start happens to land exactly on a line boundary.
		inWindow := incremental || start == 0 || offset > start
		line, n, err := buffer.read(reader, nil, -1, transcriptWindow)
		offset += n
		if n >= transcriptWindow || err != nil && (err != io.EOF || offset != size) {
			return nil, nil, false
		}
		if err == nil {
			bridge.offset = offset
			if n <= claudeBridgeLineLimit {
				bridge.observe(line)
			}
			line = line[:len(line)-1] // remove LF
			if !inWindow && state != nil {
				state.line("claude", line, nil)
			}
		} else if state != nil {
			// Analytics resumes after the partial row. The bridge resumes
			// before it. ScanLines can already return a valid JSON message.
			state.rest = bytes.Clone(line)
		}
		if !inWindow {
			continue
		}
		line = bytes.TrimSuffix(line, []byte{'\r'})
		row, decodeErr := decodeJSON[M](line, nil)
		if decodeErr != nil || row == nil {
			continue
		}
		if err == nil && state != nil {
			state.lineRecord("claude", row, int64(len(line)), nil)
		}
		messages = appendTranscriptMessage(messages, recent, line, row)
	}
	current, err := os.Stat(file.Name())
	return messages, recent, err == nil && sameStartupFile(bridge.file, current)
}
