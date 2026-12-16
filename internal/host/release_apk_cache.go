package host

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
)

const apkDigestCache = "apk-digest"

type apkDigestHint struct {
	Digest string
	MAC    []byte
}

// A restored last-write timestamp can hide a rewrite from the live catalog.
// Check the handle metadata without reading the APK on each poll.
func releaseChangeTime(path string, expected os.FileInfo) int64 {
	f, info, err := openRegularFile(path, os.ErrInvalid, nil)
	if err != nil {
		return 0
	}
	defer f.Close()
	if !sameReleaseFile(expected, info) {
		return 0
	}
	_, change, _ := startupFileIdentity(f, info)
	return change
}

// The restart cache checksum alone cannot authorize a download. Bind the
// verified digest to the original manifest and the exact APK generation.
func (entry releaseAPKCatalogEntry) digestMAC(token string, stamp startupFileStamp, digest string) []byte {
	mac := hmac.New(sha256.New, []byte(token))
	_ = json.NewEncoder(mac).Encode([]any{apkDigestCache, entry.manifestDigest, stamp, digest})
	return mac.Sum(nil)
}

func (entry *releaseAPKCatalogEntry) verifyAPK(a *App) {
	entry.verified = startupFileStamp{}
	var stamp startupFileStamp
	if a != nil && a.Config.Token != "" && a.DataDir != "" && filepath.IsAbs(entry.path) &&
		releaseMatchesCanonicalPath(filepath.Dir(entry.path)) {
		stamp, _ = stampStartupFile(entry.path, entry.file)
	}
	// A last-write timestamp alone cannot detect an in-place rewrite.
	if stamp.Changed > 0 {
		var hint apkDigestHint
		apk, _ := entry.manifest["apk"].(M)
		if loadStartupCache(a.DataDir, apkDigestCache, entry.path, &hint) &&
			releaseSHA.MatchString(hint.Digest) && (apk == nil || releaseArtifactMatches(apk, float64(stamp.Size), hint.Digest)) &&
			hmac.Equal(hint.MAC, entry.digestMAC(a.Config.Token, stamp, hint.Digest)) {
			entry.info = releaseAPKInfo(entry.path, entry.file, entry.manifest, hint.Digest)
			entry.verified = stamp
			return
		}
	}
	entry.info, _ = readReleaseAPK(entry.path, entry.file, entry.manifest)
	if entry.info == nil || stamp.Changed <= 0 {
		return
	}
	after, ok := stampStartupFile(entry.path, entry.file)
	if !ok || after != stamp {
		entry.info = nil
		return
	}
	entry.verified = stamp
	digest := S(entry.info, "sha256")
	saveStartupCache(a.DataDir, apkDigestCache, entry.path, apkDigestHint{digest, entry.digestMAC(a.Config.Token, stamp, digest)})
}

// Serve the same regular file that passed verification. An untrusted override
// or a filesystem without a reliable change indicator gets a fresh digest.
func (entry releaseAPKCatalogEntry) openAPK() *os.File {
	if entry.info == nil || !sameReleaseFile(entry.file, releaseSizedFile(entry.path, releaseAPKLimit)) {
		return nil
	}
	f, current, err := openRegularFile(entry.path, os.ErrInvalid, nil)
	if err != nil {
		return nil
	}
	if sameReleaseFile(entry.file, current) {
		if entry.verified.Changed > 0 {
			if stamp, ok := stampStartupFile(entry.path, current); ok && stamp == entry.verified {
				return f
			}
		} else if digest, err := releaseFileDigest(entry.path, current); err == nil && digest == S(entry.info, "sha256") {
			return f
		}
	}
	f.Close()
	return nil
}
