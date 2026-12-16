package host

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/version"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const releaseRepository = "lighfu/remote-code"
const releaseApplicationID = "net.ajisaiflow.remotecode"
const releaseAPKLimit = 64 << 20
const releaseMetadataLimit = 128 << 10
const portableRestartEnv = "REMOTE_CODE_PORTABLE_RESTART"

// PortableRestartExitCode signals a graceful restart to a compatible launcher.
const PortableRestartExitCode = 75

// ErrPortableRestart requests a relaunch through the portable update check.
var ErrPortableRestart = errors.New("portable server restart requested")

var releaseVersionPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)
var releaseSHA = regexp.MustCompile(`^[a-f0-9]{64}$`)
var releaseClient = &http.Client{Timeout: 60 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
	if len(via) >= 6 {
		return errors.New("too many release redirects")
	}
	return releaseTrustedURL(req.URL)
}}

func releaseTrustedURL(u *url.URL) error {
	allowed := map[string]bool{"api.github.com": true, "github.com": true, "release-assets.githubusercontent.com": true, "objects.githubusercontent.com": true}
	if u.Scheme != "https" || u.User != nil || u.Port() != "" && u.Port() != "443" || !allowed[strings.ToLower(u.Hostname())] {
		return errors.New("Distribution destination not allowed")
	}
	return nil
}
func releaseRequest(ctx context.Context, target string, limit int64) ([]byte, error) {
	r, e := http.NewRequestWithContext(ctx, "GET", target, nil)
	if e != nil {
		return nil, e
	}
	if e = releaseTrustedURL(r.URL); e != nil {
		return nil, e
	}
	r.Header.Set("User-Agent", "Remote-Code/"+Version)
	r.Header.Set("Accept", "application/vnd.github+json")
	r.Header.Set("X-GitHub-Api-Version", "2026-03-10")
	resp, e := releaseClient.Do(r)
	if e != nil {
		return nil, e
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("release download failed (%d)", resp.StatusCode)
	}
	if resp.ContentLength > limit {
		return nil, errors.New("release file exceeds size limit")
	}
	b, e := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if e != nil {
		return nil, e
	}
	if int64(len(b)) > limit {
		return nil, errors.New("release file exceeds size limit")
	}
	return b, nil
}

type releaseAssetExpectation struct {
	descriptor M
	mismatch   string
}

func releaseDownloadAsset(ctx context.Context, release M, name string, limit int64, expected *releaseAssetExpectation) ([]byte, error) {
	var asset M
	assets, _ := release["assets"].([]any)
	for _, raw := range assets {
		record, _ := raw.(map[string]any)
		if S(record, "name") != name {
			continue
		}
		if asset != nil {
			return nil, errors.New("duplicate release asset")
		}
		asset = record
	}
	if asset == nil {
		return nil, errors.New("release asset not found: " + name)
	}
	size, digest := N(asset, "size"), strings.TrimPrefix(S(asset, "digest"), "sha256:")
	target := "https://github.com/" + releaseRepository + "/releases/download/" + S(release, "tag_name") + "/" + name
	if S(asset, "state") != "uploaded" || size < 1 || size > float64(limit) || S(asset, "browser_download_url") != target || !releaseSHA.MatchString(digest) {
		return nil, errors.New("invalid release asset metadata")
	}
	if expected != nil && !releaseArtifactMatches(expected.descriptor, size, digest) {
		return nil, errors.New(expected.mismatch)
	}
	raw, err := releaseRequest(ctx, target, int64(size))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) != int64(size) || fileDigest(raw) != digest {
		return nil, errors.New("release asset SHA-256 mismatch")
	}
	return raw, nil
}

func releaseDownloadManifest(ctx context.Context, release M, name string, limit int64) (M, error) {
	return decodeJSON[M](releaseDownloadAsset(ctx, release, name, limit, nil))
}

func releaseArtifactMatches(descriptor M, size float64, sha string) bool {
	return N(descriptor, "bytes") == size && S(descriptor, "sha256") == sha
}

func releaseLatest(ctx context.Context) (M, error) {
	m, e := decodeJSON[M](releaseRequest(ctx, "https://api.github.com/repos/"+releaseRepository+"/releases/latest", 1<<20))
	if e != nil {
		return nil, e
	}
	tag := S(m, "tag_name")
	if B(m, "draft") || B(m, "prerelease") || !strings.HasPrefix(tag, "v") || !releaseVersionPattern.MatchString(tag[1:]) {
		return nil, errors.New("not a stable release")
	}
	return m, nil
}
func releaseCompare(a, b string) int {
	if !releaseVersionPattern.MatchString(a) || !releaseVersionPattern.MatchString(b) {
		return 0
	}
	return version.Compare("go"+a, "go"+b)
}
func releaseRegular(path string) (os.FileInfo, error) {
	s, e := os.Lstat(path)
	if e != nil {
		return nil, e
	}
	if !s.Mode().IsRegular() {
		return nil, errors.New("distribution file must be a regular file")
	}
	return s, nil
}

func releaseSizedFile(path string, limit int64) os.FileInfo {
	info, err := releaseRegular(path)
	if err != nil || info.Size() < 1 || info.Size() > limit {
		return nil
	}
	return info
}
func releaseValidateAPK(m M) error {
	apk := providerMap(m["apk"])
	v := S(m, "versionName")
	if N(m, "schemaVersion") != 1 || S(m, "repository") != releaseRepository || S(m, "platform") != "android" ||
		S(m, "applicationId") != releaseApplicationID || !validReleaseAPKVersion(v, N(m, "versionCode")) ||
		S(apk, "name") != "remote-code-v"+v+".apk" || N(apk, "bytes") < 1 || N(apk, "bytes") > releaseAPKLimit || !releaseSHA.MatchString(S(apk, "sha256")) {
		return errors.New("invalid Android release manifest")
	}
	return nil
}

func validReleaseAPKVersion(name string, code float64) bool {
	return releaseVersionPattern.MatchString(name) && !(code < 1 || code > 2147483647)
}

type releaseAPKState struct {
	mu             sync.Mutex
	lastCheck      time.Time
	refreshing     bool
	bundleManifest string
	catalog        map[apkCatalogKey]releaseAPKCatalogEntry
	sourceDir      string
}

type releaseAPKCatalogEntry struct {
	metadata, file os.FileInfo
	metadataChange int64
	manifest       M
	manifestDigest string
	path           string
	info           M
	verified       startupFileStamp
}

type apkCatalogFormat uint8

const (
	releaseManifestAPK apkCatalogFormat = iota
	legacyManifestAPK
	gradleMetadataAPK
)

type apkCatalogKey struct {
	path   string
	format apkCatalogFormat
}

func sameReleaseFile(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// Development APKs have local version metadata without a release descriptor.
func readReleaseAPK(path string, stat os.FileInfo, manifest M) (M, error) {
	if stat == nil {
		var err error
		stat, err = releaseRegular(path)
		if err != nil {
			return nil, err
		}
	}
	apk, _ := manifest["apk"].(map[string]any)
	if apk != nil && float64(stat.Size()) != N(apk, "bytes") {
		return nil, errors.New("APK size mismatch")
	}
	digest, err := releaseFileDigest(path, stat)
	if err != nil {
		return nil, err
	}
	if apk != nil && digest != S(apk, "sha256") {
		return nil, errors.New("APK SHA-256 mismatch")
	}
	return releaseAPKInfo(path, stat, manifest, digest), nil
}

func releaseAPKInfo(path string, stat os.FileInfo, manifest M, digest string) M {
	return M{"path": path, "sha256": digest, "size": stat.Size(), "builtAt": stat.ModTime().UnixMilli(), "versionName": manifest["versionName"], "versionCode": manifest["versionCode"]}
}

func releaseFileDigest(path string, stat os.FileInfo) (string, error) {
	changed := errors.New("distribution file changed before verification")
	f, current, e := openRegularFile(path, changed, changed)
	if e != nil {
		return "", e
	}
	defer f.Close()
	if !sameReleaseFile(stat, current) {
		return "", changed
	}
	digest := sha256.New()
	size, e := io.Copy(digest, io.LimitReader(f, stat.Size()+1))
	if e != nil || size != stat.Size() {
		return "", errors.New("distribution file size mismatch")
	}
	current, e = releaseRegular(path)
	if e != nil || !sameReleaseFile(stat, current) {
		return "", errors.New("distribution file changed during verification")
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func (s *releaseAPKState) catalogAPK(pointer string, format apkCatalogFormat, cache *App) releaseAPKCatalogEntry {
	key := apkCatalogKey{path: pointer, format: format}
	metadata := releaseSizedFile(pointer, releaseMetadataLimit)
	if metadata == nil {
		delete(s.catalog, key)
		return releaseAPKCatalogEntry{}
	}
	entry := s.catalog[key]
	change := releaseChangeTime(pointer, metadata)
	if !sameReleaseFile(entry.metadata, metadata) || change != entry.metadataChange {
		entry = releaseAPKCatalogEntry{metadata: metadata, metadataChange: change}
		if raw, err := os.ReadFile(pointer); err == nil && len(raw) <= releaseMetadataLimit {
			manifest, name := format.parse(raw)
			entry.manifest, entry.manifestDigest = manifest, fileDigest(raw)
			entry.path = filepath.Join(filepath.Dir(pointer), name)
		}
	}
	if entry.manifest != nil {
		stat := releaseSizedFile(entry.path, releaseAPKLimit)
		if stat == nil {
			entry.file, entry.info = nil, nil
		} else if !sameReleaseFile(entry.file, stat) || entry.verified.Changed > 0 && releaseChangeTime(entry.path, stat) != entry.verified.Changed {
			entry.file = stat
			entry.verifyAPK(cache)
		}
	}
	if format != gradleMetadataAPK || entry.info != nil {
		s.catalog[key] = entry
	}
	return entry
}

func (format apkCatalogFormat) parse(raw []byte) (M, string) {
	if format == gradleMetadataAPK {
		return gradleAPK(raw)
	}
	var manifest M
	if json.Unmarshal(raw, &manifest) != nil {
		return nil, ""
	}
	if format == legacyManifestAPK {
		manifest = providerMap(manifest["manifest"])
	}
	if releaseValidateAPK(manifest) != nil {
		return nil, ""
	}
	apk := providerMap(manifest["apk"])
	if format == legacyManifestAPK {
		return manifest, S(apk, "sha256") + ".apk"
	}
	return manifest, S(apk, "name")
}

func gradleAPK(raw []byte) (M, string) {
	var output struct {
		ApplicationID string `json:"applicationId"`
		Variant       string `json:"variantName"`
		Elements      []struct {
			File        string `json:"outputFile"`
			VersionName string `json:"versionName"`
			VersionCode int    `json:"versionCode"`
		} `json:"elements"`
	}
	if json.Unmarshal(raw, &output) != nil || output.ApplicationID != releaseApplicationID || output.Variant != "release" || len(output.Elements) != 1 {
		return nil, ""
	}
	entry := output.Elements[0]
	if entry.File != "app-release.apk" || !validReleaseAPKVersion(entry.VersionName, float64(entry.VersionCode)) {
		return nil, ""
	}
	return M{"versionName": entry.VersionName, "versionCode": entry.VersionCode}, entry.File
}

func releaseMatchesCanonicalPath(path string) bool {
	resolved, err := filepath.EvalSymlinks(path)
	return err == nil && platformSameResource(path, resolved)
}

func releaseAPKCache(data string, create bool) (string, error) {
	base, err := filepath.EvalSymlinks(data)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, "app-updates")
	if create {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return "", err
		}
	}
	if !releaseMatchesCanonicalPath(dir) {
		return "", errors.New("invalid APK cache path")
	}
	return dir, nil
}

func releaseSourceAPKDir() string {
	root, err := os.Getwd()
	if err != nil {
		return ""
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return ""
	}
	module, err := os.ReadFile(filepath.Join(root, "go.mod"))
	firstLine, _, _ := strings.Cut(string(module), "\n")
	if err != nil || strings.TrimSpace(firstLine) != "module github.com/"+releaseRepository {
		return ""
	}
	// go run places its executable outside the checkout, so locate Gradle's
	// release output relative to the source directory used to launch the server.
	return filepath.Join(root, "android", "app", "build", "outputs", "apk", "release")
}

func platformAPK(a *App) M {
	return clone(platformAPKEntry(a).info)
}

func platformAPKEntry(a *App) releaseAPKCatalogEntry {
	s := &a.apk
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.catalog == nil {
		s.sourceDir = releaseSourceAPKDir()
		s.catalog = make(map[apkCatalogKey]releaseAPKCatalogEntry)
		exe, _ := os.Executable()
		s.bundleManifest = filepath.Join(filepath.Dir(exe), "android", "remote-code-android.json")
	}
	best := s.catalogAPK(s.bundleManifest, releaseManifestAPK, a)
	consider := func(entry releaseAPKCatalogEntry) {
		if entry.info != nil && (best.info == nil || N(entry.info, "versionCode") >= N(best.info, "versionCode")) {
			best = entry
		}
	}
	if dir, err := releaseAPKCache(a.DataDir, false); err == nil {
		consider(s.catalogAPK(filepath.Join(dir, "current.json"), legacyManifestAPK, a))
		consider(s.catalogAPK(filepath.Join(dir, "remote-code-android.json"), releaseManifestAPK, a))
	}
	if manifest := os.Getenv("REMOTE_CODE_APK_MANIFEST"); manifest != "" {
		consider(s.catalogAPK(manifest, releaseManifestAPK, nil))
	}
	if s.sourceDir != "" && releaseMatchesCanonicalPath(s.sourceDir) {
		consider(s.catalogAPK(filepath.Join(s.sourceDir, "output-metadata.json"), gradleMetadataAPK, a))
	}
	return best
}
func platformAppUpdates(ctx context.Context, a *App) {
	pollAtInterval(ctx.Done(), 15*time.Minute, true, func(bool) bool {
		_ = releaseRefreshAPK(ctx, a)
		return true
	})
}
func releaseRefreshAPK(ctx context.Context, a *App) error {
	s := &a.apk
	platformAPK(a)
	s.mu.Lock()
	if s.refreshing || time.Since(s.lastCheck) < time.Minute {
		s.mu.Unlock()
		return nil
	}
	s.refreshing = true
	s.lastCheck = time.Now()
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.refreshing = false; s.mu.Unlock() }()
	release, e := releaseLatest(ctx)
	if e != nil {
		return e
	}
	manifest, e := releaseDownloadManifest(ctx, release, "remote-code-android.json", 1<<20)
	if e != nil {
		return e
	}
	if e = releaseValidateAPK(manifest); e != nil {
		return e
	}
	current := platformAPK(a)
	if current != nil && N(manifest, "versionCode") <= N(current, "versionCode") {
		return nil
	}
	apk, _ := manifest["apk"].(map[string]any)
	expected := &releaseAssetExpectation{apk, "APK release manifest does not match asset"}
	bytes, e := releaseDownloadAsset(ctx, release, S(apk, "name"), releaseAPKLimit, expected)
	if e != nil {
		return e
	}
	dir, e := releaseAPKCache(a.DataDir, true)
	if e != nil {
		return e
	}
	path := filepath.Join(dir, S(apk, "name"))
	if _, err := readReleaseAPK(path, nil, manifest); err != nil {
		if err := writeReleaseAPK(path, bytes); err != nil {
			return err
		}
	}
	return atomicJSON(filepath.Join(dir, "remote-code-android.json"), manifest)
}

func writeReleaseAPK(path string, data []byte) error {
	if _, err := releaseRegular(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return replaceFile(path, ".apk-", data, 0600)
}

func releaseSelect(root string) (M, string, error) {
	state, e := readJSONFile[M](filepath.Join(root, "current.json"))
	if e != nil {
		return nil, "", e
	}
	v := S(state, "version")
	if !releaseVersionPattern.MatchString(v) {
		return nil, "", errors.New("invalid current release version")
	}
	path := filepath.Join(root, "releases", v, "remote-code.exe")
	if _, e = releaseRegular(path); e != nil {
		return nil, "", e
	}
	canonical, e := filepath.EvalSymlinks(path)
	if e != nil || !strings.EqualFold(canonical, path) {
		return nil, "", errors.New("invalid release executable path")
	}
	return state, path, nil
}

func portableServerArgs(data string, args []string) []string {
	childArgs := []string{"--serve", "--data", data}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--data":
			i++
		case "--serve":
		default:
			childArgs = append(childArgs, args[i])
		}
	}
	if !platformFlag(childArgs, "--no-tunnel") && !platformFlag(childArgs, "--tunnel") {
		config, err := LoadConfig(data)
		if err == nil && config.PublicURL == "" {
			childArgs = append(childArgs, "--tunnel")
		}
	}
	return childArgs
}

// Older launchers only supervise the child. The active portable executable can
// run the launcher loop itself once and supervise subsequent restarts.
func legacyPortableRoot(exe, instance string) string {
	releaseDir := filepath.Dir(exe)
	releases := filepath.Dir(releaseDir)
	if instance == "" || !strings.EqualFold(filepath.Base(releases), "releases") {
		return ""
	}
	root, err := filepath.EvalSymlinks(filepath.Dir(releases))
	if err != nil {
		return ""
	}
	if _, err := releaseRegular(filepath.Join(root, "portable.json")); err != nil {
		return ""
	}
	if _, err := releaseRegular(exe); err != nil {
		return ""
	}
	canonicalExe, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return ""
	}
	if _, selected, err := releaseSelect(root); err == nil && strings.EqualFold(selected, canonicalExe) {
		return root
	}
	return ""
}

func startPortableChild(exe string, args []string) (*exec.Cmd, string, time.Time, error) {
	cmd := platformCommand(context.Background(), exe, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	instance := NewID()
	cmd.Env = append(os.Environ(), "REMOTE_CODE_INSTANCE="+instance, portableRestartEnv+"=1")
	err := cmd.Start()
	return cmd, instance, time.Now(), err
}

func waitPortableChild(cmd *exec.Cmd) error {
	err := cmd.Wait()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() == PortableRestartExitCode {
		return ErrPortableRestart
	}
	return err
}

type portableChildExit struct {
	err     error
	runtime time.Duration
	started bool
}

func runPortableChild(exe string, args []string) portableChildExit {
	cmd, _, started, err := startPortableChild(exe, args)
	if err != nil {
		return portableChildExit{err: err}
	}
	err = waitPortableChild(cmd)
	return portableChildExit{err: err, runtime: time.Since(started), started: true}
}

func supervisePortableChild(ctx context.Context, args []string, first portableChildExit, wait time.Duration, launch func([]string) portableChildExit) error {
	retryArgs := restartServerArgs(args)
	shortExits := 0
	for result := first; ; result = launch(retryArgs) {
		if ctx.Err() != nil || result.err == nil {
			return nil
		}
		if errors.Is(result.err, ErrPortableRestart) {
			return ErrPortableRestart
		}
		if result.runtime >= 30*time.Second {
			shortExits = 0
		} else {
			shortExits++
		}
		if !result.started || shortExits >= 3 {
			return fmt.Errorf("server process failed: %w", result.err)
		}
		fmt.Printf("[Startup] Server exited unexpectedly: %v. Restarting.\n", result.err)
		if !waitForRetry(ctx, wait) || ctx.Err() != nil {
			return nil
		}
	}
}

func runPortable(root, data string, args []string) error {
	var marker M
	raw, e := os.ReadFile(filepath.Join(root, "portable.json"))
	if e != nil {
		return e
	}
	if json.Unmarshal(raw, &marker) != nil || N(marker, "launcherProtocol") != 3 || S(marker, "runtime") != "native-go" || S(marker, "repository") != releaseRepository {
		return errors.New("unsupported native portable installation")
	}
	if _, e = os.Stat(filepath.Join(root, ".git")); e == nil {
		return errors.New("cannot update a Git checkout")
	}
	canonicalRoot, e := filepath.EvalSymlinks(root)
	if e != nil {
		return e
	}
	key := fileDigest([]byte(strings.ToLower(canonicalRoot)))[:32]
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	for ctx.Err() == nil {
		err := runPortableGeneration(ctx, canonicalRoot, data, args, key)
		if !errors.Is(err, ErrPortableRestart) {
			return err
		}
		args = restartServerArgs(args)
	}
	return nil
}

func runPortableGeneration(ctx context.Context, root, data string, args []string, key string) error {
	lease, e := platformListenPipe(platformPipeName("update", key))
	if e != nil {
		return errors.New("another launcher is preparing this installation; keep the existing terminal open")
	}
	unlock := sync.OnceFunc(func() { lease.Close() })
	defer unlock()
	oldPointer, exe, e := releaseSelect(root)
	if e != nil {
		return e
	}
	version := S(oldPointer, "version")
	pointerPath := filepath.Join(root, "current.json")
	previousExe := exe
	updated := false
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	candidate, checkErr := releaseLatest(checkCtx)
	cancel()
	if ctx.Err() != nil {
		return nil
	}
	next := strings.TrimPrefix(S(candidate, "tag_name"), "v")
	if checkErr != nil {
		fmt.Println("[Update] Could not check for server updates:", checkErr)
	} else if releaseCandidateAllowed(oldPointer, version, next) {
		fmt.Printf("\n[Update] Server %s -> %s\n[Update] Source: https://github.com/%s/releases/tag/v%s\n", version, next, releaseRepository, next)
		if platformPrompt("Download and use this update? [y/N]: ") {
			if e = releaseStage(root, candidate); e != nil {
				fmt.Println("[Update] Keeping current version:", e)
			} else if e = atomicJSON(pointerPath, M{"schemaVersion": 2, "version": next, "highestVersion": next, "previousVersion": version}); e != nil {
				return e
			} else {
				updated = true
				_, exe, e = releaseSelect(root)
				if e != nil {
					_ = atomicJSON(pointerPath, oldPointer)
					return e
				}
			}
		}
	}
	childArgs := portableServerArgs(data, args)
	launch := func(args []string) portableChildExit { return runPortableChild(exe, args) }
	const restartDelay = 1500 * time.Millisecond
	if ctx.Err() != nil {
		if updated {
			return atomicJSON(pointerPath, oldPointer)
		}
		return nil
	}
	if updated {
		cmd, instance, started, e := startPortableChild(exe, childArgs)
		if e == nil {
			finished := make(chan error, 1)
			go func() { finished <- waitPortableChild(cmd) }()
			var ready bool
			ready, e = awaitPortableStartup(ctx, finished, cmd.Process.Kill, func() bool { return probePortableIdentity(ctx, data, instance, next) })
			switch {
			case ready:
				unlock()
				result := portableChildExit{err: <-finished, runtime: time.Since(started), started: true}
				return supervisePortableChild(ctx, childArgs, result, restartDelay, launch)
			case e == nil:
				return atomicJSON(pointerPath, oldPointer)
			case errors.Is(e, ErrPortableRestart):
				return ErrPortableRestart
			}
		}
		oldPointer["failedVersions"] = append(array(oldPointer["failedVersions"]), next)
		if err := atomicJSON(pointerPath, oldPointer); err != nil {
			return err
		}
		fmt.Println("[Update] Restored previous version:", e)
		exe = previousExe
	}
	unlock()
	if updated && ctx.Err() != nil {
		return nil
	}
	return supervisePortableChild(ctx, childArgs, launch(childArgs), restartDelay, launch)
}

// A clean early exit restores the previous pointer. A restart request already
// came from a child that acquired the server port and keeps the staged version.
func awaitPortableStartup(ctx context.Context, finished <-chan error, kill func() error, healthy func() bool) (bool, error) {
	outcome, err := pollUntil(ctx.Done(), finished, startupPollInterval, 90*time.Second, false, func(bool) bool { return healthy() })
	switch outcome {
	case pollMatched:
		return true, nil
	case pollCancelled:
		<-finished
		return false, nil
	case pollExited:
		switch {
		case err == nil || ctx.Err() != nil:
			return false, nil
		case errors.Is(err, ErrPortableRestart):
			return false, ErrPortableRestart
		default:
			return false, errors.New("updated server exited before healthy startup")
		}
	default:
		_ = kill()
		<-finished
		return false, errors.New("updated server did not become healthy")
	}
}

func probePortableIdentity(ctx context.Context, data, instance, version string) bool {
	config, err := LoadConfig(data)
	if err != nil {
		return false
	}
	probe, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(probe, "GET", loopbackURL(config.Port)+"/api/meta", nil)
	req.Header.Set("Authorization", "Bearer "+config.Token)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	meta, ok, _ := readServerProbe(client, req, 1<<20)
	return ok && S(meta, "instanceId") == instance && S(meta, "version") == version
}

func releaseCandidateAllowed(pointer M, current, candidate string) bool {
	if releaseCompare(candidate, current) <= 0 {
		return false
	}
	highest := S(pointer, "highestVersion")
	return (highest == "" || releaseCompare(candidate, highest) >= 0) &&
		!slices.Contains(array(pointer["failedVersions"]), any(candidate))
}

func releaseStage(root string, release M) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	tag := S(release, "tag_name")
	version := strings.TrimPrefix(tag, "v")
	manifest, e := releaseDownloadManifest(ctx, release, "remote-code-win32-x64.json", releaseMetadataLimit)
	if e != nil {
		return e
	}
	archive := providerMap(manifest["archive"])
	if N(manifest, "schemaVersion") != 2 || S(manifest, "repository") != releaseRepository || S(manifest, "version") != version ||
		S(manifest, "platform") != "win32-x64" || S(manifest, "runtime") != "native-go" || N(manifest, "launcherProtocol") != 3 {
		archive = nil
	}
	expected := &releaseAssetExpectation{archive, "native update manifest mismatch"}
	content, e := releaseDownloadAsset(ctx, release, "remote-code-v"+version+"-win32-x64.zip", 256<<20, expected)
	if e != nil {
		return e
	}
	releasesPath := filepath.Join(root, "releases")
	if e = os.MkdirAll(releasesPath, 0700); e != nil {
		return e
	}
	canonical, e := filepath.EvalSymlinks(releasesPath)
	if e != nil || !platformSameResource(canonical, releasesPath) || !strings.EqualFold(canonical, releasesPath) {
		return errors.New("invalid releases destination")
	}
	dir, e := os.MkdirTemp(root, ".stage-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(dir)
	if e = releaseExtract(content, dir, "releases/"+version+"/"); e != nil {
		return e
	}
	source := filepath.Join(dir, "releases", version)
	exe := filepath.Join(source, "remote-code.exe")
	stat, e := releaseRegular(exe)
	if e != nil {
		return e
	}
	binary, _ := manifest["executable"].(map[string]any)
	digest, e := releaseFileDigest(exe, stat)
	if e != nil || !releaseArtifactMatches(binary, float64(stat.Size()), digest) {
		return errors.New("updated executable digest mismatch")
	}
	final := filepath.Join(releasesPath, version)
	if _, e = os.Lstat(final); e == nil {
		return errors.New("release directory already exists")
	}
	return os.Rename(source, final)
}

func releaseExtract(archive []byte, destination, prefix string) error {
	reader, e := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if e != nil {
		return e
	}
	if len(reader.File) > 8192 {
		return errors.New("too many archive entries")
	}
	seen := map[string]bool{}
	var total uint64
	for _, f := range reader.File {
		name := f.Name
		if strings.Contains(name, `\`) || strings.HasPrefix(name, "/") || strings.Contains(name, ":") || strings.ContainsRune(name, 0) || f.Mode()&os.ModeSymlink != 0 || f.UncompressedSize64 > 128<<20 {
			return errors.New("unsafe archive entry")
		}
		clean := filepath.ToSlash(filepath.Clean(name))
		if clean == ".." || strings.HasPrefix(clean, "../") || clean != strings.TrimSuffix(name, "/") {
			return errors.New("unsafe archive entry path")
		}
		key := strings.ToLower(clean)
		if seen[key] {
			return errors.New("duplicate archive entry")
		}
		seen[key] = true
		total += f.UncompressedSize64
		if total > 256<<20 {
			return errors.New("archive expands beyond limit")
		}
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		target := filepath.Join(destination, filepath.FromSlash(clean))
		rel, e := filepath.Rel(destination, target)
		if e != nil || strings.HasPrefix(rel, "..") {
			return errors.New("archive path escaped root")
		}
		if f.FileInfo().IsDir() {
			if e = os.MkdirAll(target, 0700); e != nil {
				return e
			}
			continue
		}
		if !f.Mode().IsRegular() {
			return errors.New("unsupported archive file type")
		}
		if e = os.MkdirAll(filepath.Dir(target), 0700); e != nil {
			return e
		}
		input, e := f.Open()
		if e != nil {
			return e
		}
		transfer := copyExclusiveFile(target, 0600, io.LimitReader(input, int64(f.UncompressedSize64)+1))
		input.Close()
		if e := transfer.err(); e != nil {
			return e
		}
		if uint64(transfer.size) != f.UncompressedSize64 {
			return errors.New("archive file size mismatch")
		}
	}
	return nil
}
