package host

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"unicode/utf16"
	"unicode/utf8"
)

const projectTextLimit = 2 * 1024 * 1024

var projectWrites sync.Mutex
var fileHashPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
var fileBadName = regexp.MustCompile(`[<>:"|?*]`)
var fileReservedName = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[1-9]|lpt[1-9])(?:\.|$)`)

func fileProblem(status int, message string) error { return &HTTPError{status, message} }
func fileError(w http.ResponseWriter, err error) {
	status := 400
	switch explicit, ok := errors.AsType[*HTTPError](err); {
	case ok:
		status = explicit.Status
	case errors.Is(err, os.ErrNotExist):
		status = http.StatusNotFound
	case errors.Is(err, os.ErrPermission):
		status = http.StatusForbidden
	case errors.Is(err, os.ErrExist):
		status = http.StatusConflict
	}
	writeJSON(w, status, M{"error": err.Error()})
}

type workspaceRoutes struct {
	app *App
	mux *http.ServeMux
}

func (routes workspaceRoutes) get(path string, read func(string, url.Values) (any, error)) {
	routes.handle(http.MethodGet, path, func(r *http.Request, cwd string, _ M) (any, error) { return read(cwd, r.URL.Query()) })
}

func (routes workspaceRoutes) getRoot(path string, resolve func(string) (string, error), read func(string, url.Values) (any, error)) {
	routes.get(path, func(cwd string, query url.Values) (any, error) {
		root, err := resolve(cwd)
		if err != nil {
			return nil, err
		}
		return read(root, query)
	})
}

func (routes workspaceRoutes) post(path string, write func(string, M) (M, error)) {
	routes.handle(http.MethodPost, path, func(_ *http.Request, cwd string, body M) (any, error) { return write(cwd, body) })
}

func (routes workspaceRoutes) handle(method, path string, fn func(*http.Request, string, M) (any, error)) {
	a, mux := routes.app, routes.mux
	pattern := method + " /api/sessions/{id}/" + path
	routeResponse(mux, pattern, http.StatusOK, fileError, func(w http.ResponseWriter, r *http.Request) (any, error) {
		rec, err := a.sessionInfoRecord(r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		cwd := S(rec.Info, "cwd")
		body := M{}
		if method == http.MethodPost {
			body, err = readJSON(w, r)
			if err != nil {
				return nil, err
			}
		}
		value, err := fn(r, cwd, body)
		if err == nil && method == http.MethodPost {
			gitSnapshots.invalidateWorktree(cwd)
			a.Store.noteSessionDetails(S(rec.Info, "id"), detailGit)
		}
		return value, err
	})
}
func fileKey(path string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(path)
	}
	return path
}
func fileInside(root, path string) bool {
	_, inside := fileRelativeWithin(root, path)
	return inside
}

func fileRelativeWithin(root, path string) (string, bool) {
	rel, err := filepath.Rel(root, path)
	return rel, err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
func fileInput(path string) error {
	if len(path) > 8192 || strings.Contains(path, "://") || strings.ContainsFunc(path, func(r rune) bool { return r < 32 || r == 127 }) {
		return fileProblem(400, "Invalid file path")
	}
	return nil
}
func fileChecked(root, path string) error {
	rel, inside := fileRelativeWithin(root, path)
	if !inside {
		return fileProblem(403, "Cannot open files outside the project")
	}
	if hasRestrictedPathComponent(rel, false) {
		return fileProblem(403, "Cannot edit Git internal data")
	}
	if runtime.GOOS == "windows" && strings.Contains(rel, ":") {
		return fileProblem(403, "Invalid file path")
	}
	return nil
}

func hasRestrictedPathComponent(path string, rejectParent bool) bool {
	for part := range strings.FieldsFuncSeq(path, func(r rune) bool { return r == '/' || r == '\\' }) {
		if strings.EqualFold(part, ".git") || rejectParent && part == ".." {
			return true
		}
	}
	return false
}

func fileRoot(cwd string) (string, error) {
	if !filepath.IsAbs(cwd) {
		return "", fileProblem(400, "Project working folder does not exist")
	}
	root, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(root)
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		return "", fileProblem(400, "Project working folder does not exist")
	}
	if hasRestrictedPathComponent(root, false) {
		return "", fileProblem(403, "Cannot open Git internal data")
	}
	return root, nil
}
func fileLexical(root, path string) (string, error) {
	if err := fileInput(path); err != nil {
		return "", err
	}
	path = filepath.FromSlash(strings.ReplaceAll(path, "\\", "/"))
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	path = filepath.Clean(path)
	return path, fileChecked(root, path)
}
func fileTarget(root, path string) (string, error) {
	_, resolved, err := fileTargets(root, path)
	return resolved, err
}

func fileTargets(root, path string) (lexical, resolved string, err error) {
	lexical, err = fileLexical(root, path)
	if err == nil {
		resolved, err = filepath.EvalSymlinks(lexical)
	}
	if err != nil {
		return "", "", err
	}
	return lexical, resolved, fileChecked(root, resolved)
}
func fileWriteRoot(cwd, expected string) (string, error) {
	root, err := fileRoot(cwd)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(expected) || fileKey(filepath.Clean(expected)) != fileKey(root) {
		return "", fileProblem(409, "The working folder has changed. Please reopen the file")
	}
	return root, nil
}
func relativeFileName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\\")
}

func fileName(name string) error {
	if !relativeFileName(name) {
		return fileProblem(400, "Invalid filename")
	}
	if runtime.GOOS == "windows" && (fileBadName.MatchString(name) || strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") || fileReservedName.MatchString(name)) {
		return fileProblem(400, "This name cannot be used")
	}
	return fileInput(name)
}

func fileDestination(root, requested string, creating bool) (parent, destination string, err error) {
	path, err := fileLexical(root, requested)
	if err != nil {
		return "", "", err
	}
	if creating && fileKey(path) == fileKey(root) {
		return "", "", fileProblem(409, "The project folder already exists")
	}
	name := filepath.Base(path)
	nameErr := fileName(name)
	if creating && nameErr != nil {
		return "", "", nameErr
	}
	parent, err = fileTarget(root, filepath.Dir(path))
	if err != nil {
		return "", "", err
	}
	return parent, filepath.Join(parent, name), nameErr
}

func fileRelative(root, path string) string {
	p, _ := filepath.Rel(root, path)
	if p == "." {
		return ""
	}
	return filepath.ToSlash(p)
}
func fileDigest(data []byte) string { h := sha256.Sum256(data); return hex.EncodeToString(h[:]) }
func fileVersion(path string) (version string, symlink bool, err error) {
	st, err := os.Lstat(path)
	if err != nil {
		return "", false, err
	}
	link := ""
	symlink = st.Mode()&os.ModeSymlink != 0
	if symlink {
		link, err = os.Readlink(path)
		if err != nil {
			return "", false, err
		}
	}
	identity, err := fileIdentity(path)
	if err != nil {
		return "", false, err
	}
	return fileDigest([]byte(fmt.Sprintf("%s:%d:%d:%d:%s:%s", path, st.Size(), st.ModTime().UnixNano(), st.Mode(), identity, link))), symlink, nil
}
func fileEntry(root, path string) (M, error) {
	lexical, real, st, err := fileTargetInfo(root, path)
	if err != nil {
		return nil, err
	}
	kind, size := fileKind(st)
	if kind == "" {
		return nil, fileProblem(400, "Please select a regular file or folder")
	}
	version, symlink, err := fileVersion(lexical)
	if err != nil {
		return nil, err
	}
	value := M{"root": root, "path": fileRelative(root, lexical), "name": filepath.Base(lexical), "kind": kind, "size": size, "mtime": st.ModTime().UnixMilli(), "symlink": symlink, "version": version}
	if kind == "dir" {
		return fileDirectory(root, real, "", value)
	}
	return value, nil
}

func fileTargetInfo(root, path string) (lexical, real string, info os.FileInfo, err error) {
	lexical, real, err = fileTargets(root, path)
	if err == nil {
		info, err = os.Stat(real)
	}
	return
}

func fileKind(info os.FileInfo) (string, int64) {
	if info.IsDir() {
		return "dir", 0
	}
	if info.Mode().IsRegular() {
		return "file", info.Size()
	}
	return "", 0
}

func fileList(root, path, query string) (M, error) {
	if len(query) > 800 {
		return nil, fileProblem(400, "File search query can be up to 200 characters")
	}
	if err := fileInput(query); err != nil {
		return nil, err
	}
	return fileDirectory(root, path, strings.ToLower(strings.TrimSpace(query)), nil)
}

// A detail response needs counts but does not need child rows or their order.
func fileDirectory(root, path, query string, detail M) (M, error) {
	path, err := fileTarget(root, path)
	if err != nil {
		return nil, err
	}
	items, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	entries := []M{}
	fileCount, folderCount := 0, 0
	for _, item := range items {
		if strings.EqualFold(item.Name(), ".git") {
			continue
		}
		lexical := filepath.Join(path, item.Name())
		_, _, st, err := fileTargetInfo(root, lexical)
		if err != nil {
			continue
		}
		kind, size := fileKind(st)
		switch kind {
		case "dir":
			folderCount++
		case "file":
			fileCount++
		default:
			continue
		}
		if detail == nil && strings.Contains(strings.ToLower(item.Name()), query) {
			entries = append(entries, M{"path": fileRelative(root, lexical), "name": item.Name(), "kind": kind, "size": size, "mtime": st.ModTime().UnixMilli()})
		}
	}
	if detail != nil {
		detail["fileCount"], detail["folderCount"] = fileCount, folderCount
		return detail, nil
	}
	sort.Slice(entries, func(i, j int) bool {
		if S(entries[i], "kind") != S(entries[j], "kind") {
			return S(entries[i], "kind") == "dir"
		}
		return strings.ToLower(S(entries[i], "name")) < strings.ToLower(S(entries[j], "name"))
	})
	matching := len(entries)
	entries = entries[:min(matching, 3000)]
	var parent any
	if fileKey(path) != fileKey(root) {
		parent = fileRelative(root, filepath.Dir(path))
	}
	return M{"root": root, "path": fileRelative(root, path), "parent": parent, "entries": entries, "truncated": matching > 3000, "fileCount": fileCount, "folderCount": folderCount, "matchingCount": matching}, nil
}

const fileBinaryExtensions = " bin pdf png jpg jpeg gif webp avif heic bmp ico mp3 wav flac ogg mp4 mov webm avi mkv zip gz 7z rar tar exe dll so a class jar wasm doc docx xls xlsx ppt pptx sqlite db ttf otf woff woff2 "

func fileHasBinaryExtension(path string) bool {
	return strings.Contains(fileBinaryExtensions, " "+strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")+" ")
}

func fileNormalize(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
}

func fileHasControlCharacters(text string) bool {
	return strings.ContainsFunc(text, func(r rune) bool { return r < 9 || r == 11 || r >= 14 && r <= 31 })
}

// A bounded preview can end inside a UTF-16 unit or surrogate pair.
func decodeFileUTF16(data []byte, order binary.ByteOrder, partial bool) (string, bool) {
	if partial {
		data = data[:len(data)&^1]
	} else if len(data)%2 != 0 {
		return "", false
	}
	var text strings.Builder
	for len(data) > 0 {
		unit := rune(order.Uint16(data))
		data = data[2:]
		if utf16.IsSurrogate(unit) {
			if len(data) == 0 {
				if partial && unit >= 0xd800 && unit <= 0xdbff {
					break
				}
				return "", false
			}
			unit = utf16.DecodeRune(unit, rune(order.Uint16(data)))
			if unit == utf8.RuneError {
				return "", false
			}
			data = data[2:]
		}
		text.WriteRune(unit)
	}
	return text.String(), true
}

func fileText(data []byte, partial bool) (text, encoding string, ok bool) {
	encoding = "utf-8"
	if bytes.HasPrefix(data, []byte{239, 187, 191}) {
		encoding = "utf-8-bom"
		data = data[3:]
	} else if bytes.HasPrefix(data, []byte{255, 254}) || bytes.HasPrefix(data, []byte{254, 255}) {
		encoding = "utf-16le"
		var order binary.ByteOrder = binary.LittleEndian
		if data[0] == 254 {
			encoding = "utf-16be"
			order = binary.BigEndian
		}
		decoded, valid := decodeFileUTF16(data[2:], order, partial)
		return decoded, encoding, valid && !fileHasControlCharacters(decoded)
	}
	if partial && len(data) > 0 {
		i := len(data) - 1
		for i > 0 && len(data)-i < utf8.UTFMax && !utf8.RuneStart(data[i]) {
			i--
		}
		if !utf8.FullRune(data[i:]) {
			data = data[:i]
		}
	}
	if !utf8.Valid(data) {
		return
	}
	text = string(data)
	return text, encoding, !fileHasControlCharacters(text)
}
func fileDecode(data []byte, path string) (text, encoding, ending string, ok bool) {
	encoding, ending = "utf-8", "lf"
	if fileHasBinaryExtension(path) {
		return
	}
	text, encoding, ok = fileText(data, false)
	if !ok {
		return
	}
	crlf := strings.Count(text, "\r\n")
	lf, cr := strings.Count(text, "\n")-crlf, strings.Count(text, "\r")-crlf
	if crlf > 0 && crlf >= lf && crlf >= cr {
		ending = "crlf"
	} else if cr > lf {
		ending = "cr"
	}
	text = fileNormalize(text)
	return
}
func fileEncode(text, encoding, ending string) []byte {
	text = fileNormalize(text)
	if ending == "crlf" {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	} else if ending == "cr" {
		text = strings.ReplaceAll(text, "\n", "\r")
	}
	switch encoding {
	case "utf-8-bom":
		return append([]byte{239, 187, 191}, []byte(text)...)
	case "utf-16le", "utf-16be":
		var order binary.AppendByteOrder = binary.LittleEndian
		out := []byte{255, 254}
		if encoding == "utf-16be" {
			order = binary.BigEndian
			out = []byte{254, 255}
		}
		for _, v := range utf16.Encode([]rune(text)) {
			out = order.AppendUint16(out, v)
		}
		return out
	}
	return []byte(text)
}
func openRegularFile(path string, notRegular, statFailure error) (*os.File, os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	st, err := f.Stat()
	if err == nil && st.Mode().IsRegular() {
		return f, st, nil
	}
	_ = f.Close()
	if err != nil {
		return nil, nil, cmp.Or(statFailure, err)
	}
	return nil, nil, notRegular
}

func fileDocument(root, path string) (M, error) {
	f, st, err := openRegularFile(path, fileProblem(400, "Please select a file to open code"), nil)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	result := M{"root": root, "path": fileRelative(root, path), "absolutePath": path, "name": filepath.Base(path), "text": nil, "editable": false, "revision": "", "size": st.Size(), "mtime": st.ModTime().UnixMilli(), "encoding": "unknown", "lineEnding": "unknown"}
	var data []byte
	if st.Size() <= projectTextLimit {
		data, err = io.ReadAll(io.LimitReader(f, projectTextLimit+1))
		if err != nil {
			return nil, err
		}
	}
	if st.Size() > projectTextLimit || len(data) > projectTextLimit {
		result["reason"] = "For files over 2 MB, please view or download them"
		return result, nil
	}
	result["revision"] = fileDigest(data)
	text, encoding, ending, ok := fileDecode(data, path)
	if !ok {
		result["reason"] = "Cannot edit binary or unsupported character encodings"
		return result, nil
	}
	result["text"] = text
	result["encoding"] = encoding
	result["lineEnding"] = ending
	result["editable"] = st.Mode().Perm()&0222 != 0
	if !B(result, "editable") {
		result["reason"] = "You do not have permission to save this file"
	}
	return result, nil
}

func fileOpenDocument(root, path string) (M, error) {
	path, err := fileTarget(root, path)
	if err != nil {
		return nil, err
	}
	return fileDocument(root, path)
}

func fileSave(cwd string, b M) (M, error) {
	projectWrites.Lock()
	defer projectWrites.Unlock()
	text, ok := b["text"].(string)
	if !ok || !utf8.ValidString(text) || len(text) > projectTextLimit*2 || !fileHashPattern.MatchString(S(b, "revision")) {
		return nil, fileProblem(400, "Please specify the file content and the revision at read time")
	}
	if fileHasControlCharacters(text) {
		return nil, fileProblem(400, "Contains characters that cannot be saved")
	}
	root, err := fileWriteRoot(cwd, S(b, "root"))
	if err != nil {
		return nil, err
	}
	requestedPath := S(b, "path")
	original, err := fileOpenDocument(root, requestedPath)
	if err != nil {
		return nil, err
	}
	if !B(original, "editable") {
		return nil, fileProblem(403, S(original, "reason"))
	}
	if S(original, "revision") != S(b, "revision") {
		return nil, fileProblem(409, "The file was modified on the PC. Please reload to review the content")
	}
	if fileNormalize(text) == S(original, "text") {
		return original, nil
	}
	data := fileEncode(text, S(original, "encoding"), S(original, "lineEnding"))
	if len(data) > projectTextLimit {
		return nil, fileProblem(413, "Files to save must be 2 MB or less")
	}
	path := S(original, "absolutePath")
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	tmp, err := writeTempFile(filepath.Dir(path), ".remote-code-*.tmp", data, st.Mode().Perm())
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp)
	again, err := fileTarget(root, requestedPath)
	if err != nil {
		return nil, err
	}
	current, err := fileDocument(root, path)
	if err != nil {
		return nil, err
	}
	if fileKey(again) != fileKey(path) || S(current, "revision") != S(original, "revision") {
		return nil, fileProblem(409, "The file on the PC was modified while saving. Please reload")
	}
	if err = os.Rename(tmp, path); err != nil {
		return nil, err
	}
	return fileDocument(root, path)
}
func fileCreate(cwd string, b M) (M, error) {
	projectWrites.Lock()
	defer projectWrites.Unlock()
	if S(b, "kind") != "file" && S(b, "kind") != "dir" {
		return nil, fileProblem(400, "Please specify a file or folder")
	}
	root, err := fileWriteRoot(cwd, S(b, "root"))
	if err != nil {
		return nil, err
	}
	_, path, err := fileDestination(root, S(b, "path"), true)
	if err != nil {
		return nil, err
	}
	if S(b, "kind") == "dir" {
		err = os.Mkdir(path, 0755)
	} else {
		err = copyExclusiveFile(path, 0644, strings.NewReader("")).err()
	}
	if err != nil {
		return nil, err
	}
	return M{"path": fileRelative(root, path)}, nil
}
func fileCopyTree(root, source, dest string) error {
	st, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		if _, err = fileTarget(root, source); err != nil {
			return err
		}
		link, err := os.Readlink(source)
		if err != nil {
			return err
		}
		return os.Symlink(link, dest)
	}
	if st.IsDir() {
		if err = os.Mkdir(dest, st.Mode().Perm()); err != nil {
			return err
		}
		items, err := os.ReadDir(source)
		if err != nil {
			return err
		}
		for _, item := range items {
			if strings.EqualFold(item.Name(), ".git") {
				return fileProblem(403, "Cannot copy Git internal data")
			}
			if err = fileCopyTree(root, filepath.Join(source, item.Name()), filepath.Join(dest, item.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	if !st.Mode().IsRegular() {
		return fileProblem(400, "Only regular files and folders can be copied")
	}
	src, err := os.Open(source)
	if err != nil {
		return err
	}
	defer src.Close()
	return copyExclusiveFile(dest, st.Mode().Perm(), src).err()
}

type fileTransfer struct {
	size                    int64
	copyError, storageError error
}

func (t fileTransfer) err() error { return cmp.Or(t.copyError, t.storageError) }

func copyExclusiveFile(path string, mode os.FileMode, source io.Reader) fileTransfer {
	dst, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return fileTransfer{storageError: err}
	}
	n, copyErr := io.Copy(dst, source)
	return fileTransfer{size: n, copyError: copyErr, storageError: dst.Close()}
}

func verifyFileVersion(path, expected, message string) error {
	version, _, err := fileVersion(path)
	if err == nil && version != expected {
		err = fileProblem(409, message)
	}
	return err
}

func fileAction(cwd string, b M) (M, error) {
	projectWrites.Lock()
	defer projectWrites.Unlock()
	action := S(b, "action")
	if action != "delete" && action != "copy" && action != "move" && action != "rename" {
		return nil, fileProblem(400, "Invalid file operation")
	}
	version := S(b, "version")
	if !fileHashPattern.MatchString(version) {
		return nil, fileProblem(400, "Please specify file information at confirmation time")
	}
	if action == "delete" && !B(b, "confirm") {
		return nil, fileProblem(400, "Please confirm the target to delete")
	}
	root, err := fileWriteRoot(cwd, S(b, "root"))
	if err != nil {
		return nil, err
	}
	source, real, err := fileTargets(root, S(b, "path"))
	if err != nil {
		return nil, err
	}
	if fileKey(source) == fileKey(root) {
		return nil, fileProblem(403, "Cannot perform operations on the project root")
	}
	if err = verifyFileVersion(source, version, "The target was modified on the PC. Please refresh the list and try again"); err != nil {
		return nil, err
	}
	result := func(path string, err error) (M, error) {
		if err != nil {
			return nil, err
		}
		return M{"path": fileRelative(root, path), "action": action}, nil
	}
	if action == "delete" {
		return result(source, os.RemoveAll(source))
	}
	parent, dest, err := fileDestination(root, S(b, "destination"), false)
	if err != nil {
		return nil, err
	}
	if fileKey(dest) == fileKey(root) {
		return nil, fileProblem(403, "The project root cannot be used as the destination")
	}
	if action == "rename" {
		sp, err := fileTarget(root, filepath.Dir(source))
		if err != nil {
			return nil, err
		}
		if fileKey(sp) != fileKey(parent) {
			return nil, fileProblem(400, "When renaming, please specify a name within the same folder")
		}
	}
	if source == dest && action != "copy" {
		return result(dest, nil)
	}
	st, err := os.Lstat(source)
	if err != nil {
		return nil, err
	}
	if st.IsDir() && fileInside(real, parent) {
		return nil, fileProblem(400, "Cannot copy or move a folder into itself")
	}
	if _, err = os.Lstat(dest); err == nil {
		return nil, fileProblem(409, "An item with the same name already exists in the destination")
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	from := source
	if action == "copy" {
		from = filepath.Join(parent, ".remote-code-copy-"+NewID())
		defer os.RemoveAll(from)
		if err = fileCopyTree(root, source, from); err != nil {
			return nil, err
		}
		if err = verifyFileVersion(source, version, "The target changed during copying. Please try again"); err != nil {
			return nil, err
		}
	}
	return result(dest, fileRenameExclusive(from, dest))
}

func RegisterFiles(a *App, mux *http.ServeMux) {
	routes := workspaceRoutes{a, mux}
	routes.getRoot("project/files", fileRoot, func(root string, query url.Values) (any, error) {
		return fileList(root, query.Get("path"), query.Get("query"))
	})
	routes.getRoot("project/file", fileRoot, func(root string, query url.Values) (any, error) {
		return fileOpenDocument(root, query.Get("path"))
	})
	routes.getRoot("project/entry", fileRoot, func(root string, query url.Values) (any, error) {
		return fileEntry(root, query.Get("path"))
	})
	routes.post("project/file", fileSave)
	routes.post("project/create", fileCreate)
	routes.post("project/action", fileAction)
	registerGit(routes)
	registerMedia(a, mux)
}
