package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestGitProcessOutputIsBounded(t *testing.T) {
	// Pipe copies can use io.ReaderFrom without invoking Write if the
	// destination exposes an embedded bytes.Buffer.
	out := &gitBuffer{max: 4}
	n, err := io.Copy(out, io.LimitReader(strings.NewReader("0123456789"), 10))
	if err != nil || n != 10 || !out.overflow || out.data.String() != "0123" {
		t.Fatalf("stored %q, overflow %v, read %d, error %v", out.data.String(), out.overflow, n, err)
	}
}

func TestGitWaitBoundsInheritedPipes(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	// The Git alias exits successfully while its child still holds the pipes.
	_, err := gitRun(t.TempDir(), "", 30*time.Second,
		"-c", "alias.test-inherited-pipe=!(cd / && exec sleep 8) &", "test-inherited-pipe")
	if failure, ok := errors.AsType[*HTTPError](err); !ok || failure.Status != 504 {
		t.Fatalf("expected a timeout while draining Git output, got %v", err)
	}
}

func TestGitStatusCacheConcurrentReadsAndInvalidation(t *testing.T) {
	cache := newGitStatusCache(2)
	started, release, firstDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(firstDone)
		_, _ = cache.read("slow", false, func() (M, error) {
			close(started)
			<-release
			return M{"head": "old"}, nil
		})
	}()
	<-started
	finish := sync.OnceFunc(func() { close(release); <-firstDone })
	defer finish()
	old := cache.lookup("slow", true)
	if old == nil {
		t.Fatal("a refresh should join the in-flight repository read")
	}
	read := func(key, head string, force bool) {
		t.Helper()
		done := make(chan M, 1)
		go func() {
			value, _ := cache.read(key, force, func() (M, error) { return M{"head": head}, nil })
			done <- value
		}()
		select {
		case value := <-done:
			if S(value, "head") != head {
				t.Fatalf("got %v for %s, want %s", value, key, head)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("read of %s blocked behind unrelated or invalidated snapshot", key)
		}
	}
	read("other", "independent", false)
	cache.invalidate("slow")
	read("slow", "after mutation", false)
	finish()
	if v, _ := old.wait(); S(v, "head") != "old" {
		t.Fatalf("pending response was modified: %v", v)
	}
	got, err := cache.read("slow", false, func() (M, error) { return nil, errors.New("cache miss") })
	if err != nil || S(got, "head") != "after mutation" {
		t.Fatalf("obsolete read replaced the post-mutation status: %v %v", got, err)
	}
	read("slow", "manual refresh", true)
}

func TestGitCountsAllUntrackedFilesWhenLineStatsArePartial(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	root := t.TempDir()
	if _, err := gitRun(root, "", 12*time.Second, "init"); err != nil {
		t.Fatal(err)
	}
	for i := range 9 {
		name := filepath.Join(root, fmt.Sprintf("untracked-%d.dat", i))
		if err := os.WriteFile(name, nil, 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(name, 256*1024); err != nil {
			t.Fatal(err)
		}
	}
	status, err := gitStatus(root, true)
	if err != nil {
		t.Fatal(err)
	}
	if N(status, "untrackedFiles") != 9 || N(status, "changedFiles") != 9 || !B(status, "lineStatsPartial") {
		t.Fatalf("partial line scan lost files: %v", status)
	}
	for _, file := range maps(status["files"]) {
		info, err := os.Stat(filepath.Join(root, S(file, "path")))
		if err != nil || int64(N(file, "sizeBytes")) != info.Size() || int64(N(file, "modifiedAt")) != info.ModTime().UnixMilli() {
			t.Fatalf("incorrect metadata for %v: %v", file, err)
		}
	}
}

func TestGitStatusVerifiesWorktreeBeforeCaching(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	root := t.TempDir()
	if _, err := gitRun(root, "", 12*time.Second, "init"); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(root, "nested")
	// An empty .git directory is not a worktree. Git finds the parent repo.
	if err := os.MkdirAll(filepath.Join(nested, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "root.txt"), []byte("one\ntwo"), 0644); err != nil {
		t.Fatal(err)
	}
	status, err := gitStatus(nested, true)
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if fileKey(S(status, "root")) != fileKey(canonical) || N(status, "additions") != 2 {
		t.Fatalf("wrong root or line totals: %v", status)
	}
	if gitSnapshots.lookup(fileKey(nested), false) != nil || gitSnapshots.lookup(fileKey(canonical), false) == nil {
		t.Fatal("stored snapshot under an unverified worktree path")
	}
}

func BenchmarkGitStatusPoll(b *testing.B) {
	if _, err := exec.LookPath("git"); err != nil {
		b.Skip("git is not installed")
	}
	root := b.TempDir()
	if _, err := gitRun(root, "", 12*time.Second, "init"); err != nil {
		b.Fatal(err)
	}
	for _, mode := range []struct {
		name  string
		force bool
	}{{"fresh", true}, {"cached", false}} {
		b.Run(mode.name, func(b *testing.B) {
			if _, err := gitStatus(root, true); err != nil {
				b.Fatal(err)
			}
			for b.Loop() {
				if _, err := gitStatus(root, mode.force); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestGitStatusV2RenameAndNumstat(t *testing.T) {
	text := "# branch.oid abc\x00# branch.head main\x00# branch.upstream origin/main\x00# branch.ab +2 -3\x002 R. N... 100644 100644 100644 aaa bbb R100 destination name.txt\x00source name.txt\x00? untracked.txt\x00? destination name.txt\x00"
	worktree, err := gitParseStatus(text, "root")
	if err != nil {
		t.Fatal(err)
	}
	status := worktree.info
	files := maps(status["files"])
	if len(files) != 3 || S(files[0], "path") != "destination name.txt" || S(worktree.changed["destination name.txt"], "originalPath") != "source name.txt" ||
		N(status, "ahead") != 2 || N(status, "behind") != 3 || N(status, "stagedFiles") != 1 || N(status, "untrackedFiles") != 2 {
		t.Fatalf("bad status %#v", status)
	}
	stats := gitNumstat("2\t3\t\x00old\x00new\x00", "4\t1\tnew\x00-\t-\tbinary\x00")
	if stats["new"] != (gitLineCounts{additions: 6, deletions: 4}) || !stats["binary"].binary {
		t.Fatalf("bad numstat %#v", stats)
	}
}
func TestGitNativeWorkflowAndLiteralPathspec(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	root := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if _, err := gitRun(root, "", 12*time.Second, args...); err != nil {
			t.Fatal(err)
		}
	}
	run("init", "--initial-branch=main")
	run("config", "user.name", "Test")
	run("config", "user.email", "test@example.invalid")
	name := "literal[1].txt"
	if err := os.WriteFile(filepath.Join(root, name), []byte("first\nsecond\n"), 0644); err != nil {
		t.Fatal(err)
	}
	status, err := gitStatus(root, true)
	if err != nil {
		t.Fatal(err)
	}
	if N(status, "changedFiles") != 1 || N(status, "additions") != 2 {
		t.Fatalf("bad untracked status %#v", status)
	}
	if _, err = gitMutation(root, "stage", M{"paths": []any{name}}); err != nil {
		t.Fatal(err)
	}
	status, err = gitStatus(root, false)
	if err != nil || N(status, "stagedFiles") != 1 {
		t.Fatalf("staging failed %#v %v", status, err)
	}
	if _, err = gitMutation(root, "unstage", M{"paths": []any{name}}); err != nil {
		t.Fatal(err)
	}
	status, err = gitStatus(root, false)
	if err != nil || N(status, "stagedFiles") != 0 {
		t.Fatalf("initial unstage failed %#v %v", status, err)
	}
	if _, err = gitMutation(root, "stage", M{"paths": []any{name}}); err != nil {
		t.Fatal(err)
	}
	if _, err = gitMutation(root, "commit", M{"message": "Initial files"}); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, name), []byte("changed\nsecond\n"), 0644); err != nil {
		t.Fatal(err)
	}
	diff, err := gitDiff(root, name, false)
	if err != nil {
		t.Fatal(err)
	}
	if S(diff, "text") == "" {
		t.Fatal("diff missing")
	}
	run("add", "--", name)
	if err := os.WriteFile(filepath.Join(root, name), []byte("changed\nsecond\nthird\n"), 0644); err != nil {
		t.Fatal(err)
	}
	run("remote", "add", "origin", "https://example.invalid/first.git")
	status, err = gitStatus(root, true)
	if err != nil {
		t.Fatal(err)
	}
	files, remotes := maps(status["files"]), status["remotes"].([]M)
	if len(files) != 1 || !B(files[0], "staged") || !B(files[0], "unstaged") ||
		N(files[0], "additions") != 2 || N(files[0], "deletions") != 1 ||
		len(remotes) != 1 || S(remotes[0], "url") != "https://example.invalid/first.git" {
		t.Fatalf("incomplete working tree snapshot: %v", status)
	}
	run("remote", "set-url", "origin", "https://example.invalid/second.git")
	status, err = gitStatus(root, true)
	if err != nil || S(status["remotes"].([]M)[0], "url") != "https://example.invalid/second.git" {
		t.Fatalf("refresh missed a remote change: %v %v", status, err)
	}
	a := testApp(t)
	session := a.Store.Create(M{"provider": "codex", "cwd": root})
	refs := func(path string, want int) {
		t.Helper()
		w := testRequest(a, "GET", "/api/sessions/"+S(session.Info, "id")+"/git/"+path, "")
		var rows []M
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &rows) != nil || len(rows) != want {
			t.Fatalf("%s returned %d %s, want %d rows", path, w.Code, w.Body, want)
		}
	}
	refs("log", 1)
	if _, err = gitMutation(root, "branch", M{"name": "feature/test"}); err != nil {
		t.Fatal(err)
	}
	refs("branches", 2)
	// The read cap alone marks a preview partial even when every emitted line fits.
	preview := "preview.txt"
	if err := os.WriteFile(filepath.Join(root, preview), []byte(strings.Repeat(strings.Repeat("x", 550)+"\n", 500)), 0644); err != nil {
		t.Fatal(err)
	}
	partial, err := gitDiff(root, preview, false)
	if err != nil || !B(partial, "truncated") || B(partial, "binary") {
		t.Fatalf("partial untracked diff truncated=%v binary=%v err=%v", B(partial, "truncated"), B(partial, "binary"), err)
	}
}
func TestGitRejectsUnsafePaths(t *testing.T) {
	for _, path := range []string{"../outside", "C:\\outside", ".git/config", "sub/../file", `sub\..\file`, `sub\.GiT/config`, "/absolute", "."} {
		if err := gitPath(path); err == nil {
			t.Fatalf("unsafe path accepted: %s", path)
		}
	}
	for _, path := range []string{".gitignore", "sub/..draft"} {
		if err := gitPath(path); err != nil {
			t.Fatalf("allowed path rejected: %s: %v", path, err)
		}
	}
}

func TestGitInitialPushSetsTrackingBranch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	root, remote := t.TempDir(), t.TempDir()
	run := func(cwd string, args ...string) string {
		t.Helper()
		out, err := gitRun(cwd, "", 12*time.Second, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	run(remote, "init", "--bare", "--initial-branch=main")
	run(root, "init", "--initial-branch=main")
	run(root, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "Initial")
	run(root, "remote", "add", "origin", filepath.ToSlash(remote))
	if _, err := gitMutation(root, "push", M{"remote": "origin", "setUpstream": "true"}); err == nil {
		t.Fatal("accepted a non-boolean upstream setting")
	}
	if result, err := gitMutation(root, "push", M{"remote": "origin", "setUpstream": true}); err != nil || S(result, "message") == "" {
		t.Fatalf("initial push result = %v, %v", result, err)
	}
	if got := run(root, "rev-parse", "HEAD@{upstream}"); got != run(remote, "rev-parse", "refs/heads/main") {
		t.Fatalf("upstream resolved to %q", got)
	}
	if _, err := gitMutation(root, "push", M{}); err != nil {
		t.Fatalf("could not push using the saved upstream: %v", err)
	}
}
