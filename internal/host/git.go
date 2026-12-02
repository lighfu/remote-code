package host

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

var gitWrites sync.Mutex
var gitSnapshots = newGitStatusCache(2)
var gitBase = []string{"--no-pager", "--literal-pathspecs", "-c", "color.ui=false", "-c", "core.quotepath=false", "-c", "core.fsmonitor=false", "-c", "diff.renameLimit=200", "-c", "status.renameLimit=200"}

type gitBuffer struct {
	data     bytes.Buffer
	max      int
	overflow bool
}

func (b *gitBuffer) Write(p []byte) (int, error) {
	n := len(p)
	remaining := b.max - b.data.Len()
	if remaining > 0 {
		_, _ = b.data.Write(p[:min(n, remaining)])
	}
	if n > remaining {
		b.overflow = true
	}
	return n, nil
}
func gitRun(cwd, input string, timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := HostCommand(ctx, "git", slices.Concat(gitBase, args)...)
	cmd.Dir = cwd
	cmd.WaitDelay = 2 * time.Second // Bound output draining after Git exits.
	removed := map[string]bool{"GIT_DIR": true, "GIT_WORK_TREE": true, "GIT_INDEX_FILE": true, "GIT_OBJECT_DIRECTORY": true, "GIT_ALTERNATE_OBJECT_DIRECTORIES": true, "GIT_COMMON_DIR": true, "GIT_PREFIX": true, "GIT_TERMINAL_PROMPT": true, "GCM_INTERACTIVE": true, "GIT_OPTIONAL_LOCKS": true, "GIT_PAGER": true, "LC_ALL": true}
	env := slices.DeleteFunc(os.Environ(), func(v string) bool {
		key, _, _ := strings.Cut(v, "=")
		return removed[key]
	})
	cmd.Env = append(env, "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=Never", "GIT_OPTIONAL_LOCKS=0", "GIT_PAGER=cat", "LC_ALL=C")
	if os.Getenv("GIT_SSH_COMMAND") == "" {
		cmd.Env = append(cmd.Env, "GIT_SSH_COMMAND=ssh -oBatchMode=yes")
	}
	out := &gitBuffer{max: 8 * 1024 * 1024}
	stderr := &gitBuffer{max: 64 * 1024}
	cmd.Stdout = out
	cmd.Stderr = stderr
	cmd.Stdin = strings.NewReader(input)
	err := cmd.Run()
	if ctx.Err() != nil || errors.Is(err, exec.ErrWaitDelay) {
		return "", fileProblem(504, "Git operation timed out. Please check the results before trying again.")
	}
	if out.overflow {
		return "", fileProblem(413, "Git response too large. Please reduce the scope of changes.")
	}
	if err != nil {
		if _, ok := err.(*exec.Error); ok {
			return "", fileProblem(503, "Git not found. Please install Git on your PC.")
		}
		message := strings.TrimSpace(stderr.data.String())
		if message == "" {
			message = cmp.Or(strings.TrimSpace(out.data.String()), err.Error())
		}
		return "", fileProblem(409, gitSanitize(message))
	}
	return out.data.String(), nil
}

func gitRunDiff(root string, staged bool, args ...string) (string, error) {
	flags := []string{"diff", "--no-ext-diff", "--no-textconv", "--find-renames"}
	if staged {
		flags = append(flags, "--cached")
	}
	return gitRun(root, "", 12*time.Second, append(flags, args...)...)
}

var gitCredentials = regexp.MustCompile(`(https?://)[^\s/@]+@`)
var gitANSI = regexp.MustCompile("\x1b\\[[0-9;]*[A-Za-z]")
var gitDrivePrefix = regexp.MustCompile(`^[A-Za-z]:`)

func gitSanitize(message string) string {
	message = gitCredentials.ReplaceAllString(gitANSI.ReplaceAllString(message, ""), "${1}***@")
	return message[:min(len(message), 4000)]
}
func gitRoot(cwd, missing string) (string, error) {
	if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
		return "", fileProblem(404, "Workspace folder not found.")
	}
	out, err := gitRun(cwd, "", 12*time.Second, "rev-parse", "--show-toplevel")
	var root string
	switch {
	case err == nil:
		root, err = filepath.EvalSymlinks(strings.TrimRight(out, "\r\n"))
	case strings.Contains(err.Error(), "not a git repository"), strings.Contains(err.Error(), "must be run in a work tree"):
		err = nil
	default:
		return "", err
	}
	if err == nil && root == "" && missing != "" {
		err = fileProblem(http.StatusNotFound, missing)
	}
	return root, err
}

const gitNoRepo = "This folder is not managed by Git."
const gitNoChanges = "No modified files found. Please refresh and check again."
const gitUntrackedPreviewLimit = 256 * 1024

func gitEmpty() M {
	return M{"isRepo": false, "ahead": 0, "behind": 0, "files": []M{}, "changedFiles": 0, "additions": 0, "deletions": 0, "stagedFiles": 0, "unstagedFiles": 0, "untrackedFiles": 0, "conflictedFiles": 0, "lineStatsPartial": false, "remotes": []M{}, "at": time.Now().UnixMilli()}
}

type gitWorktreeStatus struct {
	info    M
	changed map[string]M // First porcelain row for each literal path.
}

func gitParseStatus(text, root string) (gitWorktreeStatus, error) {
	result := gitEmpty()
	result["isRepo"] = true
	result["root"] = root
	result["upstream"] = nil
	result["detached"] = false
	entries := strings.Split(text, "\x00")
	files := []M{}
	changed := map[string]M{}
	counts := [...]struct{ flag, total string }{
		{"staged", "stagedFiles"}, {"unstaged", "unstagedFiles"}, {"untracked", "untrackedFiles"}, {"conflict", "conflictedFiles"},
	}
	for i := 0; i < len(entries); i++ {
		entry := entries[i]
		var file M
		switch {
		case strings.HasPrefix(entry, "# branch."):
			key, value, found := strings.Cut(entry[len("# branch."):], " ")
			switch {
			case !found:
				continue
			case key == "head":
				result["detached"] = value == "(detached)"
				if value != "(detached)" {
					result["branch"] = value
				}
			case key == "oid" && value != "(initial)":
				result["head"] = value
			case key == "upstream":
				result["upstream"] = value
			case key == "ab":
				var ahead, behind int
				fmt.Sscanf(entry, "# branch.ab +%d -%d", &ahead, &behind)
				result["ahead"], result["behind"] = ahead, behind
			}
			continue
		case strings.HasPrefix(entry, "? "):
			file = gitStatusFile(entry[2:], "??", false, true)
		case len(entry) > 2:
			count := gitStatusFieldCount[entry[0]]
			if count == 0 {
				continue
			}
			fields := strings.SplitN(entry, " ", count)
			if len(fields) != count || len(fields[1]) != 2 {
				continue
			}
			file = gitStatusFile(fields[count-1], fields[1], entry[0] == 'u', false)
			if entry[0] == '2' && i+1 < len(entries) {
				i++
				file["originalPath"] = entries[i]
			}
		default:
			continue
		}
		if len(files) == 5000 {
			return gitWorktreeStatus{}, fileProblem(413, "Changed files exceed 5000. Please reduce the scope of changes.")
		}
		files = append(files, file)
		if path := S(file, "path"); changed[path] == nil {
			changed[path] = file
		}
		for _, count := range counts {
			if B(file, count.flag) {
				result[count.total] = result[count.total].(int) + 1
			}
		}
	}
	result["files"], result["changedFiles"] = files, len(files)
	return gitWorktreeStatus{info: result, changed: changed}, nil
}

var gitStatusFieldCount = [256]int{'1': 9, '2': 10, 'u': 11}

func gitStatusFile(path, status string, conflict, untracked bool) M {
	return M{"path": path, "indexStatus": status[:1], "worktreeStatus": status[1:], "staged": !untracked && status[0] != '.', "unstaged": !untracked && status[1] != '.', "untracked": untracked, "conflict": conflict, "additions": 0, "deletions": 0, "binary": false}
}

type gitLineCounts struct {
	additions, deletions int
	binary               bool
}

func (counts gitLineCounts) with(other gitLineCounts) gitLineCounts {
	return gitLineCounts{counts.additions + other.additions, counts.deletions + other.deletions, counts.binary || other.binary}
}

func gitNumstat(outputs ...string) map[string]gitLineCounts {
	result := map[string]gitLineCounts{}
	for _, text := range outputs {
		records := strings.Split(text, "\x00")
		for i := 0; i < len(records); i++ {
			parts := strings.SplitN(records[i], "\t", 3)
			if len(parts) != 3 {
				continue
			}
			name := parts[2]
			if name == "" && i+2 < len(records) {
				i += 2
				name = records[i]
			}
			if name == "" {
				continue
			}
			a, _ := strconv.Atoi(parts[0])
			d, _ := strconv.Atoi(parts[1])
			result[name] = result[name].with(gitLineCounts{a, d, parts[0] == "-" || parts[1] == "-"})
		}
	}
	return result
}

func gitWorking(root, path string, limit int) (content []byte, binary, truncated bool, err error) {
	if err := gitPath(path); err != nil {
		return nil, false, false, err
	}
	p := filepath.Join(root, filepath.FromSlash(path))
	st, err := os.Lstat(p)
	if err != nil {
		return nil, false, false, err
	}
	if !st.Mode().IsRegular() {
		return nil, false, false, fileProblem(400, "Only regular files can be displayed")
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return nil, false, false, err
	}
	if !fileInside(root, real) {
		return nil, false, false, fileProblem(403, "Files outside the repository cannot be displayed")
	}
	changed := fileProblem(409, "The file changed while reading")
	f, actual, err := openRegularFile(p, changed, nil)
	if err != nil {
		return nil, false, false, err
	}
	defer f.Close()
	if !os.SameFile(st, actual) {
		return nil, false, false, changed
	}
	data := make([]byte, min(int(actual.Size()), limit))
	n, err := f.Read(data)
	if err != nil && n == 0 && actual.Size() > 0 {
		return nil, false, false, err
	}
	return data[:n], bytes.IndexByte(data[:n], 0) >= 0, actual.Size() > int64(limit), nil
}
func gitLines(data []byte) int {
	count := bytes.Count(data, []byte{'\n'})
	if len(data) > 0 && data[len(data)-1] != '\n' {
		count++
	}
	return count
}

var errGitResolveRoot = errors.New("resolve worktree root before reading status")

func gitStatus(cwd string, force bool) (M, error) {
	key := fileKey(filepath.Clean(cwd))
	var status M
	err := errGitResolveRoot
	if pending := gitSnapshots.lookup(key, force); pending != nil {
		status, err = pending.wait()
	} else if _, statErr := os.Lstat(filepath.Join(cwd, ".git")); cwd != "" && statErr == nil {
		// A .git marker is a hint only: verify the root alongside the snapshot.
		// Git can resolve symlinks or a core.worktree override to another path.
		status, err = gitSnapshots.read(key, force, func() (M, error) { return gitReadStatus(cwd, true) })
	}
	if err != errGitResolveRoot {
		return status, err
	}
	root, err := gitRoot(cwd, "")
	if err != nil {
		return nil, err
	}
	if root == "" {
		return gitEmpty(), nil
	}
	return gitSnapshots.read(fileKey(root), force, func() (M, error) { return gitReadStatus(root, false) })
}

func gitReadPorcelain(root string) (gitWorktreeStatus, error) {
	out, err := gitRun(root, "", 12*time.Second, "status", "--porcelain=v2", "--branch", "-z", "--untracked-files=all")
	if err != nil {
		return gitWorktreeStatus{}, err
	}
	return gitParseStatus(out, root)
}

func gitReadStatus(root string, verifyRoot bool) (M, error) {
	// The remote list is independent of both porcelain and line statistics.
	var remotes []M
	var remoteErr error
	var reads sync.WaitGroup
	actualRoot := root
	var rootErr error
	if verifyRoot {
		reads.Go(func() {
			actualRoot, rootErr = gitRoot(root, "")
			if rootErr == nil && (actualRoot == "" || fileKey(actualRoot) != fileKey(filepath.Clean(root))) {
				rootErr = errGitResolveRoot
			}
		})
	}
	reads.Go(func() { remotes, remoteErr = gitRemotes(root) })
	worktree, err := gitReadPorcelain(root)
	reads.Wait()
	if err := cmp.Or(rootErr, err, remoteErr); err != nil {
		return nil, err
	}
	status := worktree.info
	status["remotes"] = remotes
	status["root"] = actualRoot
	files := maps(status["files"])
	var outputs [2]string
	var statErrors [2]error
	reads.Go(func() {
		for _, file := range files {
			path := S(file, "path")
			if gitPath(path) != nil {
				continue
			}
			info, err := os.Lstat(filepath.Join(actualRoot, filepath.FromSlash(path)))
			if err == nil && info.Mode().IsRegular() {
				file["sizeBytes"] = info.Size()
				file["modifiedAt"] = info.ModTime().UnixMilli()
			}
		}
	})
	for i, count := range []string{"stagedFiles", "unstagedFiles"} {
		if N(status, count) == 0 {
			continue
		}
		reads.Go(func() { outputs[i], statErrors[i] = gitRunDiff(root, i == 0, "--numstat", "-z") })
	}
	reads.Wait()
	if err := cmp.Or(statErrors[0], statErrors[1]); err != nil {
		return nil, err
	}
	stats := gitNumstat(outputs[:]...)
	budget, scanned := 2*1024*1024, 0
	var totals gitLineCounts
	partial := false
	for _, file := range files {
		path := S(file, "path")
		lines := stats[path]
		untracked := B(file, "untracked")
		counted, truncated := !untracked, false
		if untracked && budget > 0 && scanned < 256 {
			scanned++
			content, binary, clipped, err := gitWorking(actualRoot, path, min(gitUntrackedPreviewLimit, budget))
			truncated = clipped
			if counted = err == nil; counted {
				budget -= len(content)
				lines.binary = binary
				if !truncated && !lines.binary {
					lines.additions = gitLines(content)
				}
			}
		}
		file["additions"], file["deletions"], file["binary"] = lines.additions, lines.deletions, lines.binary
		if !counted || truncated {
			file["lineStatsPartial"], partial = true, true
		}
		if counted {
			totals = totals.with(lines)
			partial = partial || B(file, "conflict")
		}
	}
	status["additions"], status["deletions"], status["lineStatsPartial"] = totals.additions, totals.deletions, partial || totals.binary
	return status, nil
}

func gitRemotes(root string) ([]M, error) {
	text, err := gitRun(root, "", 12*time.Second, "remote", "-v")
	if err != nil {
		return nil, err
	}
	remotes := []M{}
	seen := map[string]int{}
	for _, line := range strings.Split(text, "\n") {
		parts := strings.Fields(line)
		if len(parts) < 3 {
			continue
		}
		remote := M{"name": parts[0], "url": gitRemoteURL(parts[1])}
		if at, ok := seen[parts[0]]; !ok {
			seen[parts[0]] = len(remotes)
			remotes = append(remotes, remote)
		} else if parts[2] == "(push)" {
			remotes[at] = remote
		}
	}
	return remotes, nil
}
func gitRemoteURL(raw string) string {
	if u, err := url.Parse(raw); err == nil && (u.Scheme == "https" || u.Scheme == "http") {
		u.User = nil
		u.RawQuery = ""
		u.Fragment = ""
		return u.String()
	}
	return raw
}
func gitPath(path string) error {
	if path == "" || path == "." || len(path) > 4096 || strings.ContainsRune(path, 0) ||
		strings.HasPrefix(path, "/") || strings.HasPrefix(path, "\\") || filepath.IsAbs(path) ||
		gitDrivePrefix.MatchString(path) || hasRestrictedPathComponent(path, true) {
		return fileProblem(400, "Please specify a file within the repository.")
	}
	return nil
}
func gitDiff(cwd, path string, staged bool) (M, error) {
	if err := gitPath(path); err != nil {
		return nil, err
	}
	root, err := gitRoot(cwd, gitNoChanges)
	if err != nil {
		return nil, err
	}
	worktree, err := gitReadPorcelain(root)
	if err != nil {
		return nil, err
	}
	file := worktree.changed[path]
	if file == nil {
		return nil, fileProblem(http.StatusNotFound, gitNoChanges)
	}
	result := M{"path": path, "staged": staged, "text": "", "binary": false, "truncated": false}
	var text string
	if B(file, "untracked") && !staged {
		content, binary, truncated, err := gitWorking(root, path, gitUntrackedPreviewLimit)
		if err != nil {
			return nil, err
		}
		result["truncated"] = truncated
		if binary {
			result["binary"], result["text"] = true, "Binary file."
			return result, nil
		}
		lines := strings.ReplaceAll("+"+string(content), "\n", "\n+")
		if len(content) == 0 || content[len(content)-1] == '\n' {
			lines = strings.TrimSuffix(lines, "+")
		}
		text = fmt.Sprintf("diff --git a/%s b/%s\nnew file\n--- /dev/null\n+++ b/%s\n@@ -0,0 +1,%d @@\n%s", path, path, path, gitLines(content), lines)
	} else {
		args := []string{"--no-color", "--", path}
		if original := S(file, "originalPath"); original != "" {
			args = append(args, original)
		}
		text, err = gitRunDiff(root, staged, args...)
		if err != nil {
			return nil, err
		}
		result["binary"] = strings.Contains(text, "Binary files ") || strings.Contains(text, "GIT binary patch")
	}
	byteLimit := min(len(text), 512*1024)
	rows := strings.Split(text[:byteLimit], "\n")
	truncated := B(result, "truncated") || byteLimit < len(text) || len(rows) > 2000
	rows = rows[:min(len(rows), 2000)]
	for i, row := range rows {
		if runes := []rune(row); len(runes) > 2000 {
			rows[i] = string(runes[:1999]) + "…"
			truncated = true
		}
	}
	result["text"], result["truncated"] = strings.Join(rows, "\n"), truncated
	return result, nil
}
func gitLogAt(root string) ([]M, error) {
	status, err := gitStatus(root, false)
	if err != nil {
		return nil, err
	}
	result := []M{}
	if S(status, "head") == "" {
		return result, nil
	}
	text, err := gitRun(root, "", 12*time.Second, "log", "-30", "--format=%H%x00%h%x00%s%x00%an%x00%aI%x00", "--no-show-signature")
	if err != nil {
		return nil, err
	}
	fields := strings.Split(text, "\x00")
	for i := 0; i+4 < len(fields); i += 5 {
		hash := strings.TrimSpace(fields[i])
		if hash != "" {
			result = append(result, M{"hash": hash, "shortHash": fields[i+1], "subject": fields[i+2], "author": fields[i+3], "date": fields[i+4]})
		}
	}
	return result, nil
}
func gitBranchesAt(root string) ([]M, error) {
	text, err := gitRun(root, "", 12*time.Second, "for-each-ref", "--format=%(refname)%00%(HEAD)", "refs/heads", "refs/remotes")
	if err != nil {
		return nil, err
	}
	result := []M{}
	for _, line := range strings.Split(text, "\n") {
		ref, head, ok := strings.Cut(line, "\x00")
		if !ok || strings.ContainsRune(head, 0) || strings.HasSuffix(ref, "/HEAD") {
			continue
		}
		remote := strings.HasPrefix(ref, "refs/remotes/")
		name := strings.TrimPrefix(strings.TrimPrefix(ref, "refs/heads/"), "refs/remotes/")
		result = append(result, M{"name": name, "current": head == "*", "remote": remote})
	}
	return result, nil
}

type gitMutationSpec struct {
	args    []string
	message string
	timeout time.Duration
}

const gitLocalTimeout = 12 * time.Second
const gitLongTimeout = 45 * time.Second

var gitMutations = map[string]gitMutationSpec{
	"stage":    {[]string{"add", "--all"}, "Staged selected file(s).", gitLocalTimeout},
	"unstage":  {[]string{"restore", "--staged", "--source=HEAD"}, "Unstaged selected file(s).", gitLocalTimeout},
	"commit":   {[]string{"commit", "--file=-"}, "Committed.", gitLongTimeout},
	"fetch":    {[]string{"fetch", "--all", "--no-recurse-submodules"}, "Fetched remote information.", gitLongTimeout},
	"pull":     {[]string{"pull", "--ff-only", "--no-rebase", "--no-recurse-submodules"}, "Pulled.", gitLongTimeout},
	"checkout": {[]string{"switch", "--no-guess"}, "Switched branch.", gitLocalTimeout},
	"branch":   {[]string{"switch", "-c"}, "Created branch.", gitLocalTimeout},
	"push":     {},
}

func gitMutation(cwd, action string, b M) (M, error) {
	gitWrites.Lock()
	defer gitWrites.Unlock()
	root, err := gitRoot(cwd, gitNoRepo)
	if err != nil {
		return nil, err
	}
	defer gitSnapshots.invalidate(fileKey(root))
	worktree, err := gitReadPorcelain(root)
	if err != nil {
		return nil, err
	}
	status := worktree.info
	spec, known := gitMutations[action]
	if !known {
		return nil, fileProblem(400, "Unknown Git operation")
	}
	args := spec.args
	var input string
	switch action {
	case "stage", "unstage":
		raw, ok := b["paths"].([]any)
		if !ok || len(raw) == 0 || len(raw) > 5000 {
			return nil, fileProblem(400, "Please select a file to operate on")
		}
		selected := make([]string, 0, len(raw))
		seen := make(map[string]bool, len(raw))
		for _, value := range raw {
			path, ok := value.(string)
			if !ok {
				return nil, fileProblem(400, "Invalid file path")
			}
			if err = gitPath(path); err != nil {
				return nil, err
			}
			file := worktree.changed[path]
			if file == nil {
				return nil, fileProblem(409, "Selected modified file not found. Please refresh and check again.")
			}
			if !seen[path] {
				seen[path], selected = true, append(selected, path)
			}
			if original := S(file, "originalPath"); original != "" && !seen[original] {
				if err = gitPath(original); err != nil {
					return nil, err
				}
				seen[original], selected = true, append(selected, original)
			}
		}
		if action == "unstage" && S(status, "head") == "" {
			format, err := gitRun(root, "", spec.timeout, "rev-parse", "--show-object-format")
			if err != nil {
				return nil, err
			}
			zero := strings.Repeat("0", 40)
			if strings.TrimSpace(format) == "sha256" {
				zero = strings.Repeat("0", 64)
			}
			prefix := "0 " + zero + "\t"
			input = prefix + strings.Join(selected, "\x00"+prefix) + "\x00"
			args = []string{"update-index", "-z", "--index-info"}
		} else {
			input = strings.Join(selected, "\x00") + "\x00"
			args = slices.Concat(args, []string{"--pathspec-from-file=-", "--pathspec-file-nul"})
		}
	case "commit":
		messageText := strings.TrimSpace(S(b, "message"))
		if messageText == "" || len(messageText) > 16384 || strings.ContainsRune(messageText, 0) {
			return nil, fileProblem(400, "Please enter a commit message (up to 16 KB).")
		}
		if B(status, "detached") {
			return nil, fileProblem(409, "Please select a branch before committing.")
		}
		if N(status, "conflictedFiles") > 0 {
			return nil, fileProblem(409, "Please resolve conflicts before committing.")
		}
		if N(status, "stagedFiles") == 0 {
			return nil, fileProblem(409, "Please stage changes before committing.")
		}
		input = messageText + "\n"
	case "pull":
		if B(status, "detached") || S(status, "upstream") == "" {
			return nil, fileProblem(409, "Please select a branch with an upstream tracking branch.")
		}
		if N(status, "conflictedFiles") > 0 {
			return nil, fileProblem(409, "Please resolve conflicts before pulling.")
		}
	case "checkout", "branch":
		name := S(b, "branch")
		if action == "branch" {
			name = S(b, "name")
		}
		if name == "" || len(name) > 300 || strings.HasPrefix(name, "-") || strings.ContainsRune(name, 0) {
			return nil, fileProblem(400, "Please specify a branch.")
		}
		if action == "branch" {
			if _, err = gitRun(root, "", spec.timeout, "check-ref-format", "--branch", name); err != nil {
				return nil, err
			}
		} else {
			branches, err := gitBranchesAt(root)
			if err != nil {
				return nil, err
			}
			if !slices.ContainsFunc(branches, func(branch M) bool { return S(branch, "name") == name && !B(branch, "remote") }) {
				return nil, fileProblem(400, "Please select a local branch.")
			}
		}
		args = slices.Concat(args, []string{name})
	case "push":
		return gitPush(root, status, b)
	}
	out, err := gitRun(root, input, spec.timeout, args...)
	if err != nil {
		return nil, err
	}
	return gitMutationResult(out, spec.message), nil
}

func gitMutationResult(output, fallback string) M {
	return M{"message": gitSanitize(cmp.Or(strings.TrimSpace(output), fallback))}
}

func gitConfig(root, key string) string {
	out, err := gitRun(root, "", 12*time.Second, "config", "--get", key)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}
func gitPush(root string, status, b M) (M, error) {
	branch, head := S(status, "branch"), S(status, "head")
	if B(status, "detached") || branch == "" {
		return nil, fileProblem(409, "Please select a branch before pushing.")
	}
	if head == "" {
		return nil, fileProblem(409, "Please create a commit first.")
	}
	if N(status, "conflictedFiles") > 0 {
		return nil, fileProblem(409, "Please resolve conflicts before pushing.")
	}
	setUpstream, validUpstream := b["setUpstream"].(bool)
	if _, provided := b["setUpstream"]; provided && !validUpstream {
		return nil, fileProblem(400, "Invalid tracking branch specified")
	}
	configured := gitConfig(root, "branch."+branch+".remote")
	merge := gitConfig(root, "branch."+branch+".merge")
	requestedRemote := S(b, "remote")
	remote := cmp.Or(requestedRemote, configured)
	remotes, err := gitRemotes(root)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(remotes, func(v M) bool { return S(v, "name") == remote }) {
		return nil, fileProblem(409, "Select a remote destination and run the initial push.")
	}
	if !setUpstream && requestedRemote == "" && merge == "" {
		return nil, fileProblem(409, "No upstream tracking branch. Select a destination and run the initial push.")
	}
	target := "refs/heads/" + branch
	if !setUpstream && remote == configured && strings.HasPrefix(merge, "refs/heads/") {
		target = merge
	}
	if _, err := gitRun(root, "", 12*time.Second, "check-ref-format", target); err != nil {
		return nil, err
	}
	out, err := gitRun(root, "", 45*time.Second, "-c", "remote."+remote+".mirror=false", "push", "--no-force", "--no-follow-tags", "--recurse-submodules=no", "--", remote, head+":"+target)
	if err != nil {
		return nil, err
	}
	if setUpstream {
		after, err := gitReadPorcelain(root)
		if err != nil {
			return nil, err
		}
		if S(after.info, "branch") != branch || S(after.info, "head") != head {
			return nil, fileProblem(409, "Pushed successfully, but upstream was not set because the branch on the PC changed. Please refresh and check.")
		}
		for _, setting := range []struct{ suffix, value string }{{"remote", remote}, {"merge", target}} {
			if _, err = gitRun(root, "", 12*time.Second, "config", "branch."+branch+"."+setting.suffix, setting.value); err != nil {
				return nil, err
			}
		}
	}
	return gitMutationResult(out, "Pushed."), nil
}
func registerGit(routes workspaceRoutes) {
	routes.get("git", func(cwd string, query url.Values) (any, error) {
		return gitStatus(cwd, query.Get("force") == "1")
	})
	routes.get("git/diff", func(cwd string, query url.Values) (any, error) {
		return gitDiff(cwd, query.Get("path"), query.Get("staged") == "1")
	})
	for _, refs := range []struct {
		path string
		read func(string) ([]M, error)
	}{{"git/log", gitLogAt}, {"git/branches", gitBranchesAt}} {
		routes.getRoot(refs.path, func(cwd string) (string, error) { return gitRoot(cwd, gitNoRepo) }, func(root string, _ url.Values) (any, error) {
			return refs.read(root)
		})
	}
	for action := range gitMutations {
		routes.post("git/"+action, func(cwd string, b M) (M, error) {
			if expected, ok := b["cwd"]; ok {
				value, ok := expected.(string)
				if !ok {
					return nil, fileProblem(400, "Invalid workspace folder specified")
				}
				left, _ := filepath.Abs(value)
				right, _ := filepath.Abs(cwd)
				if fileKey(left) != fileKey(right) {
					return nil, fileProblem(409, "Workspace folder has changed. Please reopen Git details")
				}
			}
			return gitMutation(cwd, action, b)
		})
	}
}
