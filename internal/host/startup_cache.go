package host

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// A restart hint is valid only for the same file generation. Include the
// path, file identity and both ends of the file without persisting log text.
type startupFileStamp struct {
	Size     int64
	Modified int64
	Changed  int64
	Digest   string
}

func sameStartupFile(a, b os.FileInfo) bool {
	return a != nil && b != nil && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime()) && os.SameFile(a, b)
}

func stampStartupFile(path string, expected os.FileInfo) (startupFileStamp, bool) {
	return stampStartupPrefix(path, expected, -1)
}

// Log writers normally append. Check the original identity and boundaries at
// the saved offset, not the new EOF. A replacement, truncation or changed
// boundary invalidates every cursor derived from the old generation.
func matchStartupPrefix(path string, info os.FileInfo, old startupFileStamp) bool {
	if info == nil || old.Size < 0 || info.Size() < old.Size {
		return false
	}
	curr, ok := stampStartupPrefix(path, info, old.Size)
	return ok && (curr == old || info.Size() > old.Size && curr.Modified >= old.Modified && curr.Digest == old.Digest)
}

func stampStartupPrefix(path string, expected os.FileInfo, length int64) (startupFileStamp, bool) {
	var empty startupFileStamp
	f, err := os.Open(path)
	if err != nil {
		return empty, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || expected != nil && !sameStartupFile(expected, info) {
		return empty, false
	}
	if length < 0 {
		length = info.Size()
	}
	if length > info.Size() {
		return empty, false
	}
	identity, changed, ok := startupFileIdentity(f, info)
	if !ok {
		return empty, false
	}
	digest := sha256.New()
	fmt.Fprintf(digest, "%s\x00%s\x00", path, identity)
	var sample [512]byte
	for _, offset := range []int64{0, max(512, length/2-256), max(1024, length-512)} {
		if offset >= length {
			break
		}
		b := sample[:min(512, length-offset)]
		if _, err := f.ReadAt(b, offset); err != nil {
			return empty, false
		}
		digest.Write(b)
	}
	if after, err := os.Stat(path); err != nil || !sameStartupFile(info, after) {
		return empty, false
	}
	return startupFileStamp{length, info.ModTime().UnixNano(), changed, hex.EncodeToString(digest.Sum(nil))}, true
}

func startupCachePath(dataDir, purpose, key string) string {
	return filepath.Join(dataDir, "startup-cache", fmt.Sprintf("%x.json", sha256.Sum256([]byte(purpose+"\x00"+key))))
}

// These hints are disposable. Bind them to the parser version and checksum
// the record so a truncated or damaged hint falls back to a regular replay.
const maxStartupCache = 2048 << 10

func startupChecksum(purpose, key string, body []byte) string {
	version := Version
	// The watcher retry fix did not change the saved state or parsers.
	if version == "0.20.17" {
		version = "0.20.16"
	}
	switch purpose {
	case apkDigestCache:
		// The signed APK stamp is independent of server upgrades.
		version = "apk-sha256-v1"
	case "watch", "watch-index", codexIdleCache, claudeAnalyticsCache, claudeUsageCache:
		// This update changes local session loading only. Reuse the previous
		// transcript cursors without opting future parser changes into reuse.
		if version == "0.20.16" {
			version = "0.20.15"
		}
	}
	return fmt.Sprintf("%x", sha256.Sum256(append([]byte("v1\x00"+version+"\x00"+purpose+"\x00"+key+"\x00"), body...)))
}

type startupEnvelope struct {
	Digest string
	Body   json.RawMessage
}

func loadStartupCache(dataDir, purpose, key string, dst any) bool {
	if dataDir == "" || key == "" {
		return false
	}
	f, err := os.Open(startupCachePath(dataDir, purpose, key))
	if err != nil {
		return false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxStartupCache+1))
	var record startupEnvelope
	if err != nil || len(data) > maxStartupCache || json.Unmarshal(data, &record) != nil || record.Digest != startupChecksum(purpose, key, record.Body) {
		return false
	}
	return json.Unmarshal(record.Body, dst) == nil
}

func saveStartupCache(dataDir, purpose, key string, value any) {
	if dataDir == "" || key == "" {
		return
	}
	body, err := json.Marshal(value)
	if err != nil || len(body)+128 > maxStartupCache {
		return
	}
	path := startupCachePath(dataDir, purpose, key)
	if os.MkdirAll(filepath.Dir(path), 0700) != nil {
		return
	}
	data, err := json.Marshal(startupEnvelope{startupChecksum(purpose, key, body), body})
	if err != nil {
		return
	}
	_ = replaceFile(path, ".restart-*.tmp", data, 0600)
}
