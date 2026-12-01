package host

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

var mediaFormats = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif",
	".webp": "image/webp", ".bmp": "image/bmp", ".svg": "image/svg+xml",
	".mp4": "video/mp4", ".m4v": "video/mp4", ".mov": "video/quicktime", ".webm": "video/webm",
	".mkv": "video/x-matroska", ".avi": "video/x-msvideo", ".3gp": "video/3gpp", ".3gpp": "video/3gpp",
}
var mediaNonLocal = regexp.MustCompile(`(?i)^(https?|data|content):`)
var mediaDriveURL = regexp.MustCompile(`^[\\/]+([A-Za-z]:[\\/])`)
var mediaExternalLink = regexp.MustCompile(`(?i)^(https?|mailto|tel):`)
var mediaSlashDrive = regexp.MustCompile(`^/[A-Za-z]:`)

const mediaImageLimit = 40 << 20
const mediaVideoLimit = 512 << 20

const mediaTextExtensions = " txt md markdown json jsonl yaml yml toml ini cfg conf log csv tsv xml svg html htm css scss js mjs cjs ts tsx jsx py rb go rs java kt kts c h cpp hpp cs swift php sh bash zsh ps1 bat cmd sql gradle properties env gitignore dockerfile makefile lua r dart vue svelte "

func mediaMime(path string) string {
	ext := strings.ToLower(filepath.Ext(path))
	if v := mediaFormats[ext]; v != "" {
		return v
	}
	if strings.Contains(mediaTextExtensions, " "+strings.TrimPrefix(ext, ".")+" ") {
		switch ext {
		case ".json":
			return "application/json"
		case ".md":
			return "text/markdown"
		case ".html", ".htm":
			return "text/html"
		default:
			return "text/plain"
		}
	}
	if v := mime.TypeByExtension(ext); v != "" {
		return strings.SplitN(v, ";", 2)[0]
	}
	return "application/octet-stream"
}
func MediaID(path string) string { return base64.RawURLEncoding.EncodeToString([]byte(path)) }
func mediaPath(raw, cwd string) string {
	p := strings.TrimPrefix(strings.TrimSpace(raw), "@")
	if len(p) >= 2 && ((p[0] == '"' && p[len(p)-1] == '"') || (p[0] == '\'' && p[len(p)-1] == '\'')) {
		p = p[1 : len(p)-1]
	}
	if p == "" || mediaNonLocal.MatchString(p) {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(p), "file://") {
		p = p[len("file://"):]
		if p == "" {
			return ""
		}
	}
	if strings.Contains(p, "%") {
		if decoded, err := url.PathUnescape(p); err == nil {
			p = decoded
		}
	}
	if p[0] == '/' || p[0] == '\\' {
		p = mediaDriveURL.ReplaceAllString(p, "$1")
	}
	return mediaAbsolutePath(p, cwd)
}

func mediaAbsolutePath(p, cwd string) string {
	if !filepath.IsAbs(p) {
		if cwd == "" {
			return ""
		}
		p = filepath.Join(cwd, p)
	}
	return filepath.Clean(p)
}
func mediaFileInfo(path string, video bool) os.FileInfo {
	limit := int64(mediaImageLimit)
	if video {
		limit = mediaVideoLimit
	}
	if st, err := os.Stat(path); err == nil && st.Mode().IsRegular() && st.Size() <= limit {
		return st
	}
	return nil
}
func MediaFromPath(raw, cwd string) string {
	return localMediaID(mediaPath(raw, cwd), "image")
}
func mediaKind(ext string) string {
	if ext == ".svg" {
		return ""
	}
	kind, _, _ := strings.Cut(mediaFormats[ext], "/")
	return kind
}
func localMediaID(path, expected string) string {
	if mediaKind(strings.ToLower(filepath.Ext(path))) == expected && mediaFileInfo(path, expected == "video") != nil {
		return MediaID(path)
	}
	return ""
}
func MediaFromBase64(dataDir, data, contentType string) string {
	return MediaID(storeBase64Image(dataDir, data, contentType))
}

func storeBase64Image(dataDir, data, contentType string) string {
	if at := strings.Index(data, ","); strings.HasPrefix(data, "data:") && at >= 0 {
		data = data[at+1:]
	}
	if len(data) > 56*1024*1024 {
		return ""
	}
	bytes, err := base64.StdEncoding.DecodeString(data)
	if err != nil || len(bytes) > mediaImageLimit {
		return ""
	}
	ext := ".png"
	for k, v := range mediaFormats {
		if v == contentType && strings.HasPrefix(v, "image/") && k != ".svg" {
			ext = k
			break
		}
	}
	directory := filepath.Join(dataDir, "media")
	if os.MkdirAll(directory, 0700) != nil {
		return ""
	}
	path := filepath.Join(directory, fileDigest(bytes)[:32]+ext)
	if _, err = os.Stat(path); err != nil && os.WriteFile(path, bytes, 0600) != nil {
		return ""
	}
	return path
}

var mediaQuoted = regexp.MustCompile(`(?:@)?["']([^"'\r\n]+)["']`)
var mediaMarkdown = regexp.MustCompile(`!?\[[^\]]*\]\(\s*<?([^)>]+)>?\s*\)`)
var mediaBare = regexp.MustCompile("([^\\s`'\"<>|*?()\\[\\]]+\\.(?i:png|jpe?g|gif|webp|bmp|mp4|m4v|mov|webm|mkv|avi|3gpp?))\\b")

type mediaReferences struct{ images, videos []string }

func (refs *mediaReferences) group(kind string) *[]string {
	switch kind {
	case "image":
		return &refs.images
	case "video":
		return &refs.videos
	}
	return nil
}

func (refs *mediaReferences) add(path string, limit int) {
	kind := mediaKind(strings.ToLower(filepath.Ext(path)))
	if out := refs.group(kind); out != nil && (limit == 0 || len(*out) < limit) && mediaFileInfo(path, kind == "video") != nil {
		if id := MediaID(path); limit == 0 || !slices.Contains(*out, id) {
			*out = append(*out, id)
		}
	}
}

func (refs mediaReferences) attach(entry M) M {
	return refs.write(entry, false)
}

func (refs mediaReferences) write(entry M, merge bool) M {
	for _, field := range [...]struct {
		key string
		ids []string
	}{{"media", refs.images}, {"videos", refs.videos}} {
		ids := field.ids
		if merge {
			var existing []string
			switch entry[field.key].(type) {
			case []string, []any:
				existing = providerAnswerList(entry[field.key])
			}
			seen := make(map[string]bool, len(existing)+len(ids))
			for _, id := range existing {
				seen[id] = true
			}
			ids = slices.DeleteFunc(ids, func(id string) bool {
				duplicate := seen[id]
				seen[id] = true
				return duplicate
			})
			ids = slices.Concat(existing, ids)
		}
		if len(ids) != 0 {
			entry[field.key] = ids
		}
	}
	return entry
}

func appendUniqueMedia(ids []string, id string) []string {
	if id != "" && !slices.Contains(ids, id) {
		return append(ids, id)
	}
	return ids
}

func MediaInText(text, cwd string) ([]string, []string) {
	refs := mediaReferences{[]string{}, []string{}}
	for _, re := range []*regexp.Regexp{mediaQuoted, mediaMarkdown, mediaBare} {
		for _, m := range re.FindAllStringSubmatch(text, 64) {
			refs.add(mediaPath(m[1], cwd), 12)
		}
	}
	return refs.images, refs.videos
}
func EnrichEntryMedia(dataDir, cwd string, entry M) M {
	text := S(entry, "text") + "\n" + S(entry, "output") + "\n" + S(entry, "detail") + "\n" + S(entry, "title")
	images, videos := MediaInText(text, cwd)
	refs := mediaReferences{images, videos}
	if strings.EqualFold(S(entry, "tool"), "Read") {
		paths := append([]string{S(entry, "path"), S(entry, "title")}, providerAnswerList(entry["files"])...)
		for _, raw := range paths {
			refs.add(mediaPath(raw, cwd), 0)
		}
	}
	return refs.write(entry, true)
}

var mediaLineFragment = regexp.MustCompile(`(?i)#L(\d+)(?:-L?\d+)?$`)
var mediaLineColon = regexp.MustCompile(`^(.*?):(\d+)(?::\d+)?$`)

func mediaResolveLink(raw, cwd string) (string, any, os.FileInfo) {
	p := strings.TrimSpace(raw)
	if p == "" || mediaExternalLink.MatchString(p) {
		return "", nil, nil
	}
	fileURI := strings.HasPrefix(strings.ToLower(p), "file://")
	if !fileURI {
		literal := mediaAbsolutePath(p, cwd)
		if st, err := os.Stat(literal); err == nil {
			return literal, nil, st
		}
	}
	p = strings.TrimPrefix(p, "file://")
	if mediaSlashDrive.MatchString(p) {
		p = p[1:]
	}
	var line any
	if match := mediaLineFragment.FindStringSubmatchIndex(p); match != nil {
		n, _ := strconv.Atoi(p[match[2]:match[3]])
		line = n
		p = p[:match[0]]
	}
	if fileURI {
		if decoded, err := url.PathUnescape(p); err == nil {
			p = decoded
		}
	}
	direct := mediaAbsolutePath(p, cwd)
	if st, err := os.Stat(direct); err == nil {
		return direct, line, st
	}
	if m := mediaLineColon.FindStringSubmatch(p); m != nil {
		q := mediaAbsolutePath(m[1], cwd)
		if st, err := os.Stat(q); err == nil {
			n, _ := strconv.Atoi(m[2])
			return q, n, st
		}
	}
	return direct, line, nil
}
func mediaLinkInfo(raw, cwd string) (M, error) {
	path, line, st := mediaResolveLink(raw, cwd)
	if path == "" {
		return nil, fileProblem(400, "This link is not a file on the PC")
	}
	info := M{"path": path, "name": filepath.Base(path), "line": line, "mime": mediaMime(path), "exists": false, "kind": "missing", "size": 0, "mtime": 0}
	if st == nil {
		return info, nil
	}
	info["exists"] = true
	info["mtime"] = st.ModTime().UnixMilli()
	info["size"] = st.Size()
	info["kind"] = "binary"
	if st.IsDir() {
		info["kind"] = "dir"
		info["size"] = 0
		return info, nil
	}
	ext := strings.ToLower(filepath.Ext(path))
	if kind := mediaKind(ext); kind != "" {
		info["kind"] = kind
		info["mediaId"] = MediaID(path)
		return info, nil
	}
	if !st.Mode().IsRegular() || fileHasBinaryExtension(path) {
		return info, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return info, nil
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, projectTextLimit))
	if err != nil {
		return info, nil
	}
	truncated := st.Size() > int64(len(data))
	text, encoding, ok := fileText(data, truncated)
	if !ok && encoding == "utf-8" && !utf8.Valid(data) && strings.Contains(mediaTextExtensions, " "+strings.TrimPrefix(ext, ".")+" ") {
		// Preserve the text preview of legacy-encoded source files.
		text, _, ok = fileText(bytes.ToValidUTF8(data, []byte("�")), truncated)
	}
	if ok {
		info["kind"] = "text"
		info["text"] = text
		info["truncated"] = truncated
	}
	return info, nil
}

var uploadIDPattern = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$`)
var uploadMIMEPattern = regexp.MustCompile(`(?i)^[a-z0-9!#$&^_.+-]+/[a-z0-9!#$&^_.+-]+$`)

const legacyUploadLimit = 50 * 1024 * 1024
const uploadLimit = 512 * 1024 * 1024

func uploadName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if len(name) > 240 || !relativeFileName(name) {
		return "", fileProblem(400, "Invalid filename")
	}
	if err := fileInput(name); err != nil {
		return "", err
	}
	return name, nil
}
func uploadStoredName(name string) string {
	name = strings.Map(func(r rune) rune {
		if strings.ContainsRune(`<>:"|?*%#`, r) {
			return '_'
		}
		return r
	}, name)
	name = cmp.Or(strings.TrimRight(name, ". "), "attachment")
	if fileReservedName.MatchString(name) {
		name = "_" + name
	}
	return name
}
func uploadBinary(r *http.Request) bool {
	contentType, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	return strings.EqualFold(strings.TrimSpace(contentType), "application/octet-stream")
}

func uploadRequestInfo(r *http.Request) (uploadMetadata, error) {
	query := r.URL.Query()
	name, err := uploadName(query.Get("name"))
	if err != nil {
		return uploadMetadata{}, err
	}
	contentType := query.Get("mime")
	if contentType == "" {
		contentType = mediaMime(name)
	}
	if len(contentType) > 160 || !uploadMIMEPattern.MatchString(contentType) {
		return uploadMetadata{}, fileProblem(400, "Invalid file format")
	}
	return uploadMetadata{Name: name, MIME: strings.ToLower(contentType), Size: -1}, nil
}

func uploadPayloadPath(dir, name string) string {
	return filepath.Join(dir, "file", uploadStoredName(name))
}

func uploadMetadataPath(dir string) string { return filepath.Join(dir, "metadata.json") }

func receiveUpload(dataDir string, r *http.Request) (published M, err error) {
	if !uploadBinary(r) {
		return nil, errUploadMediaType
	}
	meta, err := uploadRequestInfo(r)
	if err != nil {
		return nil, err
	}
	if r.ContentLength > legacyUploadLimit {
		return nil, fileProblem(413, "File is too large (up to 50 MB)")
	}
	id := NewID()
	directory := filepath.Join(dataDir, "attachments", id)
	if err = os.MkdirAll(filepath.Join(directory, "file"), 0700); err != nil {
		return nil, err
	}
	defer func() {
		if published == nil {
			_ = os.RemoveAll(directory)
		}
	}()
	path := uploadPayloadPath(directory, meta.Name)
	transfer := copyExclusiveFile(path+".part", 0600, io.LimitReader(r.Body, legacyUploadLimit+1))
	if transfer.size > legacyUploadLimit {
		return nil, fileProblem(413, "File is too large (up to 50 MB)")
	}
	if transfer.copyError != nil {
		return nil, errUploadInterrupted
	}
	if transfer.storageError != nil {
		return nil, transfer.storageError
	}
	if r.ContentLength >= 0 && transfer.size != r.ContentLength {
		return nil, errUploadInterrupted
	}
	if err = os.Rename(path+".part", path); err != nil {
		return nil, err
	}
	return publishUploadMetadata(directory, id, meta, transfer.size)
}

func publishUploadMetadata(dir, id string, meta uploadMetadata, size int64) (M, error) {
	metadata := M{"id": id, "name": meta.Name, "mime": meta.MIME, "size": size}
	if err := atomicJSON(uploadMetadataPath(dir), metadata); err != nil {
		return nil, err
	}
	return metadata, nil
}
func (a *App) attachmentStorage() string {
	if a.Config.AttachmentStorage != "" {
		return a.Config.AttachmentStorage
	}
	return a.DataDir
}

var attachmentNotFound = fileProblem(404, "Attachment not found. Please choose the file again")

func readPublishedUpload(directory, id string) (M, error) {
	meta, err := readJSONFile[M](uploadMetadataPath(directory))
	if err != nil || S(meta, "id") != id {
		return nil, attachmentNotFound
	}
	name, err := uploadName(S(meta, "name"))
	if err != nil {
		return nil, err
	}
	path := uploadPayloadPath(directory, name)
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() != int64(N(meta, "size")) || st.Size() > uploadLimit {
		return nil, attachmentNotFound
	}
	meta["path"] = path
	return meta, nil
}

func ResolveUploads(dataDir string, value any, fallback ...string) ([]M, error) {
	result := []M{}
	if value == nil {
		return result, nil
	}
	ids, ok := value.([]any)
	if !ok || len(ids) > 10 {
		return nil, fileProblem(400, "Up to 10 attachments can be specified")
	}
	seen := map[string]bool{}
	directories := slices.Concat([]string{dataDir}, fallback)
	for _, raw := range ids {
		id, ok := raw.(string)
		if !ok || !uploadIDPattern.MatchString(id) {
			return nil, fileProblem(400, "Invalid attachment ID")
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		var meta M
		var err error
		for i, directory := range directories {
			if i != 0 && directory == dataDir {
				continue
			}
			if meta, err = readPublishedUpload(filepath.Join(directory, "attachments", id), id); err != attachmentNotFound {
				break
			}
		}
		if err != nil {
			return nil, err
		}
		result = append(result, meta)
	}
	return result, nil
}
func AttachmentsPrompt(text string, files []M) string {
	if len(files) == 0 {
		return text
	}
	if text != "" {
		text += "\n\n"
	}
	text += "Attachments (saved on PC):"
	for _, file := range files {
		name := strings.NewReplacer("\\", "\\\\", "[", "\\[", "]", "\\]").Replace(S(file, "name"))
		text += fmt.Sprintf("\n- [%s](<%s>) (%d bytes)", name, filepath.ToSlash(S(file, "path")), int64(N(file, "size")))
	}
	return text
}

const rawFileLimit = 60 << 20
const rawFilePageLimit = 1 << 20

// Large files may only be fetched in bounded pages. Never serve the full file
// when an If-Range condition would cause ServeContent to ignore Range.
func boundedRawFileRange(r *http.Request, etag string) bool {
	if condition := r.Header.Get("If-Range"); condition != "" && condition != etag {
		return false
	}
	value, ok := strings.CutPrefix(r.Header.Get("Range"), "bytes=")
	if !ok {
		return false
	}
	left, right, ok := strings.Cut(value, "-")
	if !ok {
		return false
	}
	start, err1 := strconv.ParseUint(left, 10, 63)
	end, err2 := strconv.ParseUint(right, 10, 63)
	return err1 == nil && err2 == nil && start <= end && end-start < rawFilePageLimit
}

func rawFileRoute(mux *http.ServeMux, pattern string, status int, fn func(*http.Request) (any, error)) {
	routeResponse(mux, pattern, status, fileError, func(_ http.ResponseWriter, r *http.Request) (any, error) { return fn(r) })
}

func streamFileRoute(mux *http.ServeMux, pattern string, serve func(http.ResponseWriter, *http.Request) error) {
	routeResponse(mux, pattern, handlerWritesResponse, fileError, func(w http.ResponseWriter, r *http.Request) (any, error) { return nil, serve(w, r) })
}

func registerMedia(a *App, mux *http.ServeMux) {
	storage := a.attachmentStorage()
	link := func(r *http.Request) (raw, cwd string) {
		query := r.URL.Query()
		if rec := a.Store.infoRecord(query.Get("session")); rec != nil {
			return query.Get("link"), S(rec.Info, "cwd")
		}
		return query.Get("link"), ""
	}
	rawFileRoute(mux, "GET /api/file", http.StatusOK, func(r *http.Request) (any, error) {
		return mediaLinkInfo(link(r))
	})
	streamFileRoute(mux, "GET /api/file/raw", func(w http.ResponseWriter, r *http.Request) error {
		path, _, st := mediaResolveLink(link(r))
		missing := fileProblem(404, "File not found")
		if st == nil || !st.Mode().IsRegular() {
			return missing
		}
		f, st, err := openRegularFile(path, missing, missing)
		if err != nil {
			return err
		}
		defer f.Close()
		etag := fmt.Sprintf(`"%x-%x"`, st.Size(), st.ModTime().UnixNano())
		if st.Size() > rawFileLimit && !boundedRawFileRange(r, etag) {
			return fileProblem(413, "File is too large (up to 60 MB)")
		}
		w.Header().Set("Content-Type", mediaMime(path))
		w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(filepath.Base(path)))
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("ETag", etag)
		http.ServeContent(w, r, filepath.Base(path), st.ModTime(), io.NewSectionReader(f, 0, st.Size()))
		return nil
	})
	rawFileRoute(mux, "POST /api/uploads", http.StatusOK, func(r *http.Request) (any, error) {
		return receiveUpload(storage, r)
	})
	registerChunkedUploads(storage, mux)
	streamFileRoute(mux, "GET /api/media/{mediaID}", func(w http.ResponseWriter, r *http.Request) error {
		decoded, err := base64.RawURLEncoding.DecodeString(r.PathValue("mediaID"))
		path := string(decoded)
		if err != nil || !filepath.IsAbs(path) {
			return fileProblem(404, "Image not found")
		}
		format := mediaFormats[strings.ToLower(filepath.Ext(path))]
		video := strings.HasPrefix(format, "video/")
		var st os.FileInfo
		if format != "" {
			st = mediaFileInfo(path, video)
		}
		if video && st == nil {
			path = sentVideoFile(a.DataDir, path)
			st = mediaFileInfo(path, true)
		}
		if st == nil {
			return fileProblem(404, "Media file not found")
		}
		w.Header().Set("Content-Type", mediaMime(path))
		w.Header().Set("Cache-Control", "private, max-age=60")
		w.Header().Set("Vary", "Authorization, CF-Access-Client-Id, CF-Access-Client-Secret")
		w.Header().Set("ETag", fmt.Sprintf(`W/"%x-%x"`, st.Size(), st.ModTime().UnixMilli()))
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		http.ServeContent(w, r, filepath.Base(path), st.ModTime(), f)
		return nil
	})
}
