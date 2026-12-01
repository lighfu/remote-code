package host

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	stdmaps "maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
)

//go:embed setting-fields.json
var settingFieldsJSON string

//go:embed control-paths.json
var controlPathsJSON string

var managedSettingFields = providerMap(manageJSON(settingFieldsJSON))
var managedControlPaths = providerMap(manageJSON(controlPathsJSON))

func (a *App) registerControlPaths(mux *http.ServeMux) {
	route(mux, "GET /api/control-paths", func(r *http.Request, b M) (any, error) {
		snapshot := snapshotMap(managedControlPaths)
		snapshot["at"] = nowMS()
		_, active := a.Store.countSessionsBy("provider", true)
		for _, p := range maps(snapshot["providers"]) {
			count := active[S(p, "id")]
			for _, mode := range maps(p["modes"]) {
				mode["activeSessions"] = count
			}
		}
		return snapshot, nil
	})
}
func manageFiles(provider string) []M {
	root := providerHome(provider)
	var files []M
	switch provider {
	case "claude":
		files = []M{{"id": "settings", "label": "settings.json", "path": filepath.Join(root, "settings.json"), "description": "Claude Code settings"}, {"id": "rules", "label": "CLAUDE.md", "path": filepath.Join(root, "CLAUDE.md"), "description": "Shared instructions"}}
	case "codex":
		files = []M{{"id": "config", "label": "config.toml", "path": filepath.Join(root, "config.toml"), "description": "Codex settings"}, {"id": "agents", "label": "AGENTS.md", "path": filepath.Join(root, "AGENTS.md"), "description": "Shared instructions"}}
	case "antigravity":
		files = []M{{"id": "settings", "label": "settings.json", "path": filepath.Join(root, "antigravity-cli", "settings.json"), "description": "Antigravity settings"}, {"id": "mcp", "label": "mcp_config.json", "path": filepath.Join(root, "config", "mcp_config.json"), "description": "MCP servers"}, {"id": "rules", "label": "GEMINI.md", "path": filepath.Join(root, "GEMINI.md"), "description": "Shared instructions"}}
	}
	for _, f := range files {
		_, err := os.Stat(S(f, "path"))
		f["exists"] = err == nil
	}
	return files
}
func manageFile(provider, id string) (M, error) {
	for _, f := range manageFiles(provider) {
		if S(f, "id") == id {
			return f, nil
		}
	}
	return nil, errors.New("Cannot open this file")
}

var manageSecret = regexp.MustCompile(`(?im)(["']?[\w.-]*(?:token|secret|password|api_key|apikey|api-key|auth)[\w.-]*["']?\s*[=:]\s*["']?)([^"'\r\n]{5,})`)
var manageBearer = regexp.MustCompile(`(?i)(Bearer\s+)[A-Za-z0-9._~+/=-]{6,}`)
var manageSecretKey = regexp.MustCompile(`(?i)token|secret|key|password|authorization`)
var manageMCPName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
var manageSkillName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,79}$`)
var manageConfirmationHash = regexp.MustCompile(`^[A-Fa-f0-9]{64}$`)

func manageMaskDeep(v any, secret bool) any {
	switch value := v.(type) {
	case map[string]any:
		out := M{}
		for k, x := range value {
			out[k] = manageMaskDeep(x, secret || manageSecretKey.MatchString(k) || k == "env" || k == "headers" || k == "http_headers" || k == "env_http_headers")
		}
		return out
	case []any:
		out := make([]any, len(value))
		for i, x := range value {
			out[i] = manageMaskDeep(x, secret)
		}
		return out
	case string:
		if secret {
			return "••••"
		}
	}
	return v
}

func manageMask(text string) string {
	return manageSecret.ReplaceAllString(manageBearer.ReplaceAllString(text, "${1}••••"), "${1}••••")
}

func readOptionalManagedFile(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return raw, err
}

func manageBackup(path string) error {
	raw, err := readOptionalManagedFile(path)
	if err != nil || raw == nil {
		return err
	}
	backup := path + ".remote-code.bak"
	if info, e := os.Lstat(backup); e == nil && !info.Mode().IsRegular() {
		return errors.New("Invalid settings backup destination")
	} else if e != nil && !errors.Is(e, os.ErrNotExist) {
		return e
	}
	return replaceFile(backup, ".settings-backup-*.tmp", raw, 0600)
}
func manageWrite(path, text string) error {
	if strings.Contains(text, "••••") {
		return errors.New("Masked values remain; files containing secrets cannot be saved here")
	}
	raw := []byte(text)
	switch filepath.Ext(path) {
	case ".json", ".toml":
		if err := decodeManagedSettings(path, raw, nil); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if err := manageBackup(path); err != nil {
		return err
	}
	return replaceFile(path, ".settings-*.tmp", raw, 0600)
}

func decodeManagedSettings(path string, raw []byte, target any) error {
	if strings.HasSuffix(path, ".toml") {
		return toml.Unmarshal(raw, cmp.Or(target, any(new(M))))
	}
	return json.Unmarshal(raw, cmp.Or(target, any(new(any))))
}

func manageRead(path string) (M, error) {
	raw, err := readOptionalManagedFile(path)
	if err != nil {
		return nil, err
	}
	if raw == nil {
		return M{}, nil
	}
	var m M
	if err := decodeManagedSettings(path, raw, &m); err != nil {
		return nil, err
	}
	return providerMap(m), nil
}
func manageParent(m M, key string, create bool) (M, string) {
	for segment, rest, nested := strings.Cut(key, "."); nested; segment, rest, nested = strings.Cut(key, ".") {
		child, ok := m[segment].(M)
		if create && !ok {
			child = M{}
			m[segment] = child
		}
		m, key = child, rest
	}
	return m, key
}

func manageFields(provider string) []M {
	key := cmp.Or(map[string]string{"codex": "CODEX_FIELDS", "antigravity": "AGY_FIELDS"}[provider], "CLAUDE_FIELDS")
	return maps(snapshotValue(managedSettingFields[key]))
}
func manageRun(ctx context.Context, provider string, args ...string) (string, error) {
	path, err := FindProviderExecutable(provider)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	cmd := HostCommand(ctx, path, args...)
	cmd.Dir, _ = os.UserHomeDir()
	cmd.Env = append(os.Environ(), "NO_COLOR=1", "FORCE_COLOR=0")
	out, err := cmd.CombinedOutput()
	text := string(out)
	if err != nil {
		return text, fmt.Errorf("%s: %s", provider, manageMask(strings.TrimSpace(text)))
	}
	return text, nil
}

func manageRunJSON(ctx context.Context, provider string, args ...string) (any, error) {
	text, err := manageRun(ctx, provider, args...)
	if err != nil {
		return nil, err
	}
	return manageJSON(text), nil
}

func manageJSON(text string) any {
	var v any
	if json.Unmarshal([]byte(strings.TrimSpace(text)), &v) == nil {
		return v
	}
	for _, line := range slices.Backward(strings.Split(text, "\n")) {
		if json.Unmarshal([]byte(strings.TrimSpace(line)), &v) == nil {
			return v
		}
	}
	return nil
}
func manageArg(value string) error {
	if value == "" || strings.HasPrefix(value, "-") || strings.ContainsAny(value, "\x00\r\n") {
		return errors.New("Invalid name")
	}
	return nil
}

func (a *App) manageCodex(ctx context.Context, method string, params M) (M, error) {
	result, err := a.Providers["codex"].Do(ctx, "manageRequest", nil, M{"method": method, "params": params})
	return providerMap(result), err
}

func (a *App) writeCodexSetting(ctx context.Context, key string, value any, merge string) error {
	_, err := a.manageCodex(ctx, "config/value/write", M{"keyPath": key, "value": value, "mergeStrategy": merge})
	return err
}

func validClaudeScope(scope string) bool {
	return scope == "user" || scope == "local" || scope == "project"
}

func manageMaskedJSON(value any) string {
	raw, _ := json.MarshalIndent(manageMaskDeep(value, false), "", "  ")
	return string(raw)
}

func registerManagedResource[T any](mux *http.ServeMux, path, provider string, list func(context.Context, string) (T, error), run func(context.Context, string, string, M) (any, error), actions ...string) {
	route(mux, "GET "+path, func(r *http.Request, _ M) (any, error) { return list(r.Context(), provider) })
	for _, action := range actions {
		route(mux, "POST "+path+"/"+action, func(r *http.Request, b M) (any, error) {
			return run(r.Context(), provider, action, b)
		})
	}
}

func (a *App) manageSettings(r *http.Request, provider string, _ Provider, b M) (any, error) {
	writing := r.Method == http.MethodPost
	fields := manageFields(provider)
	key, value := S(b, "key"), b["value"]
	if writing {
		index := slices.IndexFunc(fields, func(f M) bool { return S(f, "key") == key })
		if index < 0 {
			return nil, errors.New("Immutable setting: " + key)
		}
		if value == "" {
			value = nil
		}
		if value != nil {
			switch field := fields[index]; S(field, "type") {
			case "bool":
				value = value == true || value == "true"
			case "choice":
				if !slices.ContainsFunc(maps(field["options"]), func(opt M) bool { return opt["id"] == value }) {
					return nil, errors.New("Invalid option")
				}
			default:
				value = fmt.Sprint(value)
			}
		}
		if provider == "codex" {
			return nil, a.writeCodexSetting(r.Context(), key, value, "replace")
		}
	}
	files := manageFiles(provider)
	path := S(files[0], "path")
	m, err := manageRead(path)
	if err != nil {
		return nil, err
	}
	if writing {
		parent, leaf := manageParent(m, key, true)
		if value == nil {
			delete(parent, leaf)
		} else {
			parent[leaf] = value
		}
		raw, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			return nil, err
		}
		return nil, manageWrite(path, string(raw))
	}
	if provider == "codex" {
		result, err := a.manageCodex(r.Context(), "config/read", M{})
		if err != nil {
			return nil, err
		}
		if config, ok := result["config"].(M); ok {
			m = config
		}
	}
	for _, f := range fields {
		f["value"] = nil
		parent, leaf := manageParent(m, S(f, "key"), false)
		if v := parent[leaf]; v != nil {
			f["value"] = fmt.Sprint(v)
		}
	}
	return M{"fields": fields, "files": files}, nil
}

func (a *App) registerManage(mux *http.ServeMux) {
	settings := withPathValue("provider", a.provider, a.manageSettings)
	route(mux, "GET /api/manage/{provider}/settings", settings)
	route(mux, "POST /api/manage/{provider}/settings/set", settings)
	for _, action := range []string{"read", "write"} {
		route(mux, "POST /api/manage/{provider}/file/"+action, func(r *http.Request, b M) (any, error) {
			f, err := manageFile(r.PathValue("provider"), S(b, "id"))
			if err != nil {
				return nil, err
			}
			path := S(f, "path")
			if action == "write" {
				return nil, manageWrite(path, S(b, "text"))
			}
			raw, err := readOptionalManagedFile(path)
			if err != nil {
				return nil, err
			}
			text := manageMask(string(raw))
			return M{"path": path, "text": text, "masked": text != string(raw)}, nil
		})
	}
	for _, provider := range []string{"claude", "codex", "antigravity"} {
		prefix := "/api/manage/" + provider
		if provider == "claude" {
			prefix = "/api/claude"
		}
		registerManagedResource(mux, prefix+"/mcp", provider, manageMCPList, a.manageMCP, "get", "add", "remove", "enable")
		registerManagedResource(mux, prefix+"/skills", provider, a.manageSkills, a.manageSkill, "read", "create", "write", "delete", "enable")
		registerManagedResource(mux, prefix+"/plugins", provider, managePlugins, func(ctx context.Context, provider, _ string, b M) (any, error) {
			return managePluginAction(ctx, provider, S(b, "action"), b)
		}, "action")
	}
	route(mux, "GET /api/claude/plugins/search", func(r *http.Request, b M) (any, error) {
		result, err := manageRunJSON(r.Context(), "claude", "plugin", "list", "--json", "--available")
		if err != nil {
			return nil, err
		}
		available := maps(providerMap(result)["available"])
		if len(available) == 0 {
			return []M{}, nil
		}
		installed, err := manageRunJSON(r.Context(), "claude", "plugin", "list", "--json")
		if err != nil {
			return nil, err
		}
		return claudePluginSearchRows(available, maps(installed), r.URL.Query().Get("q")), nil
	})
	route(mux, "POST /api/claude/plugins/install", func(r *http.Request, b M) (any, error) {
		return managePluginAction(r.Context(), "claude", "install", b)
	})
	for _, operation := range []string{"add", "action"} {
		route(mux, "POST /api/claude/marketplaces/"+operation, func(r *http.Request, b M) (any, error) {
			action, name, flags := "add", S(b, "source"), []string{"--json"}
			if operation == "action" {
				action, name, flags = S(b, "action"), S(b, "name"), nil
				if action != "update" && action != "remove" {
					return nil, errors.New("Invalid action")
				}
			}
			if err := manageArg(name); err != nil {
				return nil, err
			}
			args := append([]string{"plugin", "marketplace", action, name}, flags...)
			out, err := manageRun(r.Context(), "claude", args...)
			return M{"message": strings.TrimSpace(out)}, err
		})
	}
}

func claudePluginSearchRows(available, installed []M, query string) []M {
	installedIDs := make(map[string]bool)
	for _, row := range installed {
		installedIDs[cmp.Or(S(row, "id"), S(row, "pluginId"))] = true
	}
	words := strings.Fields(strings.ToLower(query))
	out := []M{}
	for _, row := range available {
		id := S(row, "pluginId")
		if id == "" {
			continue
		}
		name, description := S(row, "name"), S(row, "description")
		hay := strings.ToLower(id + " " + name + " " + description)
		if slices.ContainsFunc(words, func(word string) bool { return !strings.Contains(hay, word) }) {
			continue
		}
		marketplace := S(row, "marketplace")
		if marketplace == "" {
			_, marketplace, _ = strings.Cut(id, "@")
		}
		out = append(out, M{"id": id, "name": name, "description": providerTruncate(description, 400), "marketplace": marketplace, "installed": installedIDs[id]})
		if len(out) == 80 {
			break
		}
	}
	return out
}

func manageMCPList(ctx context.Context, p string) ([]M, error) {
	args := []string{"mcp", "list"}
	if p == "codex" {
		args = append(args, "--json")
	}
	out, err := manageRun(ctx, p, args...)
	if err != nil {
		return nil, err
	}
	rows := []M{}
	if p == "codex" {
		for _, server := range maps(manageJSON(out)) {
			transport, _ := server["transport"].(map[string]any)
			target := S(transport, "url")
			if target == "" {
				target = S(transport, "command")
				for _, arg := range array(transport["args"]) {
					target += " " + fmt.Sprint(arg)
				}
			}
			on := B(server, "enabled")
			status := "Disabled"
			if on {
				status = "Enabled"
			}
			rows = append(rows, manageMCPRow(server["name"], target, status, on, !on, false))
		}
		return rows, nil
	}
	for line := range strings.SplitSeq(out, "\n") {
		if p == "claude" {
			name, detail, found := strings.Cut(strings.TrimSpace(line), ": ")
			end := strings.LastIndex(detail, " - ")
			if !found || end < 0 {
				continue
			}
			status := detail[end+3:]
			state := strings.ToLower(status)
			connected := strings.Contains(state, "connected") && !strings.Contains(state, "failed")
			rows = append(rows, manageMCPRow(name, detail[:end], status, connected, strings.Contains(state, "disabled"), strings.HasPrefix(name, "claude.ai ")))
			continue
		}
		cols := strings.Fields(line)
		if len(cols) >= 4 && !strings.EqualFold(cols[0], "name") {
			on := strings.EqualFold(cols[2], "enabled")
			rows = append(rows, manageMCPRow(cols[0], strings.Join(cols[3:], " "), cols[2], on, !on, false))
		}
	}
	return rows, nil
}

func manageMCPRow(name any, target, status string, connected, disabled, connector bool) M {
	return M{"name": name, "target": target, "status": status, "ok": connected, "disabled": disabled, "connector": connector}
}

func manageMCPAddArgs(p, name string, b M) ([]string, error) {
	transport := cmp.Or(S(b, "transport"), "stdio")
	command := S(b, "command")
	if p == "claude" {
		scope := cmp.Or(S(b, "scope"), "user")
		if !validClaudeScope(scope) {
			return nil, errors.New("Invalid scope")
		}
		fields := []string{"url", "headers"}
		if transport == "stdio" {
			if command == "" {
				return nil, errors.New("Please enter a command to run")
			}
			fields = []string{"command", "args", "env"}
		}
		conf := M{"type": transport}
		for _, field := range fields {
			conf[field] = b[field]
		}
		raw, _ := json.Marshal(conf)
		return []string{"mcp", "add-json", name, string(raw), "-s", scope}, nil
	}
	args := []string{"mcp", "add"}
	if transport == "stdio" {
		if err := manageArg(command); err != nil {
			return nil, err
		}
		for key, value := range providerMap(b["env"]) {
			args = append(args, "--env", key+"="+fmt.Sprint(value))
		}
		args = append(args, name, "--", command)
		for _, arg := range array(b["args"]) {
			args = append(args, fmt.Sprint(arg))
		}
		return args, nil
	}
	url := S(b, "url")
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		return nil, errors.New("Invalid MCP URL")
	}
	headers := providerMap(b["headers"])
	if p == "codex" {
		if len(headers) > 0 {
			return nil, errors.New("Configure Codex HTTP MCP headers in PC config.toml")
		}
		return append(args, name, "--url", url), nil
	}
	for key, value := range headers {
		header := key + ": " + fmt.Sprint(value)
		if strings.ContainsAny(header, "\r\n\x00") {
			return nil, errors.New("Invalid MCP header")
		}
		args = append(args, "--header", header)
	}
	return append(args, "--type", "http", name, url), nil
}

func (a *App) manageMCP(ctx context.Context, p, action string, b M) (any, error) {
	name := S(b, "name")
	if err := manageArg(name); err != nil {
		return nil, err
	}
	if p == "antigravity" && action == "get" {
		config, e := manageRead(filepath.Join(providerHome(p), "config", "mcp_config.json"))
		if e != nil {
			return nil, e
		}
		servers, _ := config["mcpServers"].(map[string]any)
		server, ok := servers[name]
		if !ok {
			return nil, errors.New("MCP configuration not found")
		}
		return M{"name": name, "scope": nil, "text": manageMaskedJSON(server)}, nil
	}
	args := []string{"mcp", action, name}
	switch action {
	case "enable":
		if p == "codex" {
			if !manageMCPName.MatchString(name) {
				return nil, errors.New("Invalid MCP server name")
			}
			rows, e := manageMCPList(ctx, p)
			if e != nil {
				return nil, e
			}
			if !slices.ContainsFunc(rows, func(row M) bool { return S(row, "name") == name }) {
				return nil, errors.New("MCP server not found")
			}
			return nil, a.writeCodexSetting(ctx, "mcp_servers."+name+".enabled", B(b, "enabled"), "upsert")
		}
		if !B(b, "enabled") {
			args[1] = "disable"
		}
	case "add":
		var err error
		if args, err = manageMCPAddArgs(p, name, b); err != nil {
			return nil, err
		}
	case "get":
		if p == "codex" {
			args = append(args, "--json")
		}
	case "remove":
		if scope := S(b, "scope"); p == "claude" && scope != "" {
			if !validClaudeScope(scope) {
				return nil, errors.New("Invalid scope")
			}
			args = append(args, "-s", scope)
		}
	}
	out, err := manageRun(ctx, p, args...)
	if err != nil {
		return nil, err
	}
	if action != "get" {
		return nil, nil
	}
	text := manageMask(strings.TrimSpace(out))
	var scope any
	switch p {
	case "claude":
		if parsed := claudeMCPScope(out); parsed != "" {
			scope = parsed
		}
	case "codex":
		if v := manageJSON(out); v != nil {
			text = manageMaskedJSON(v)
		}
	}
	return M{"name": name, "scope": scope, "text": text}, nil
}

func claudeMCPScope(output string) string {
	for _, line := range strings.Split(output, "\n") {
		key, value, found := strings.Cut(strings.TrimSpace(line), ":")
		if !found || !strings.EqualFold(strings.TrimSpace(key), "scope") {
			continue
		}
		fields := strings.Fields(strings.ToLower(value))
		if len(fields) == 0 {
			return ""
		}
		scope := fields[0]
		if strings.HasPrefix(scope, "user") {
			return "user"
		}
		if scope == "local" || scope == "project" {
			return scope
		}
		return ""
	}
	return ""
}

func manageSkillRoots(p string) []string {
	root := providerHome(p)
	switch p {
	case "claude":
		return []string{filepath.Join(root, "skills")}
	case "codex":
		home, _ := os.UserHomeDir()
		return []string{filepath.Join(root, "skills"), filepath.Join(home, ".agents", "skills")}
	case "antigravity":
		return []string{filepath.Join(root, "config", "skills")}
	}
	return []string{filepath.Join("config", "skills")}
}
func manageSkills(p string) []M {
	out := []M{}
	readRoot := func(root, source string, personal bool) {
		dirs, _ := os.ReadDir(root)
		for _, dir := range dirs {
			path := filepath.Join(root, dir.Name(), "SKILL.md")
			raw, err := os.ReadFile(path)
			if personal && err != nil {
				// Keep listing personal skills that exist but could not be read.
				_, err = os.Stat(path)
			}
			if err != nil {
				continue
			}
			name, description := manageSkillFrontmatter(string(raw))
			editable := personal && !strings.HasPrefix(dir.Name(), ".")
			out = append(out, M{"name": cmp.Or(name, dir.Name()), "description": description, "source": source, "path": path, "editable": editable, "enabled": nil})
		}
	}
	for _, root := range manageSkillRoots(p) {
		readRoot(root, "My Skills", true)
	}
	for source, root := range manageExtraSkillRoots(p) {
		readRoot(root, source, false)
	}
	sortManagedSkills(out)
	return out
}

func sortManagedSkills(rows []M) {
	sort.SliceStable(rows, func(i, j int) bool {
		if left, right := B(rows[i], "editable"), B(rows[j], "editable"); left != right {
			return left
		}
		return strings.ToLower(S(rows[i], "name")) < strings.ToLower(S(rows[j], "name"))
	})
}
func manageExtraSkillRoots(p string) map[string]string {
	root := providerHome(p)
	out := map[string]string{}
	switch p {
	case "antigravity":
		return map[string]string{"Built-in (CLI)": filepath.Join(root, "antigravity-cli", "builtin", "skills"), "Built-in": filepath.Join(root, "antigravity", "builtin", "skills")}
	case "claude":
		registry, e := manageRead(filepath.Join(root, "plugins", "installed_plugins.json"))
		if e != nil {
			return out
		}
		for id, versions := range providerMap(registry["plugins"]) {
			rows := maps(versions)
			if i := slices.IndexFunc(rows, func(row M) bool { return S(row, "installPath") != "" }); i >= 0 {
				out[id] = filepath.Join(S(rows[i], "installPath"), "skills")
			}
		}
	}
	return out
}
func manageSkillPath(p, path string, requireEditable bool) (string, bool, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", false, err
	}
	real, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", false, err
	}
	base := filepath.Base(real)
	if base == "SKILL.md" {
		for _, root := range manageSkillRoots(p) {
			if rel, inside := relativeSkillPath(root, real); inside && !strings.HasPrefix(rel, ".system"+string(filepath.Separator)) {
				return real, true, nil
			}
		}
	}
	if requireEditable {
		return "", false, errors.New("This skill cannot be modified")
	}
	if !strings.EqualFold(base, "SKILL.md") {
		return "", false, errors.New("Cannot open this file")
	}
	roots := slices.AppendSeq(manageSkillRoots(p), stdmaps.Values(manageExtraSkillRoots(p)))
	if p == "codex" {
		home, _ := os.UserHomeDir()
		roots = append(roots, providerHome(p), filepath.Join(home, ".cache", "codex-runtimes"))
	}
	for _, root := range roots {
		if _, inside := relativeSkillPath(root, real); inside {
			return real, false, nil
		}
	}
	return "", false, errors.New("Cannot open this file")
}
func manageSkillFrontmatter(text string) (string, string) {
	body, hasHeader := strings.CutPrefix(strings.ReplaceAll(text, "\r\n", "\n"), "---\n")
	header, _, closed := strings.Cut(body, "\n---")
	if !hasHeader || !closed {
		return "", ""
	}
	lines := strings.Split(header, "\n")
	fields := map[string]string{}
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		if value == "" || strings.HasPrefix(value, ">") || strings.HasPrefix(value, "|") {
			var parts []string
			for i+1 < len(lines) && (strings.HasPrefix(lines[i+1], " ") || strings.HasPrefix(lines[i+1], "\t")) {
				i++
				parts = append(parts, strings.TrimSpace(lines[i]))
			}
			separator := " "
			if strings.HasPrefix(value, "|") {
				separator = "\n"
			}
			value = strings.Join(parts, separator)
		}
		if strings.HasPrefix(value, `"`) {
			if unquoted, e := strconv.Unquote(value); e == nil {
				value = unquoted
			}
		} else {
			value = strings.Trim(value, "'")
		}
		fields[strings.TrimSpace(key)] = value
	}
	return fields["name"], fields["description"]
}
func (a *App) manageSkills(ctx context.Context, p string) ([]M, error) {
	if p != "codex" {
		return manageSkills(p), nil
	}
	response, e := a.manageCodex(ctx, "skills/list", M{"cwds": []string{providerHome(p)}, "forceReload": true})
	if e != nil {
		return nil, e
	}
	rows := []M{}
	scopes := map[string]string{"user": "My Skills", "repo": "Repository", "system": "Built-in", "admin": "Admin"}
	for _, data := range maps(response["data"]) {
		for _, skill := range maps(data["skills"]) {
			path := S(skill, "path")
			_, _, err := manageSkillPath(p, path, true)
			source := cmp.Or(S(skill, "pluginId"), scopes[S(skill, "scope")])
			description := cmp.Or(S(providerMap(skill["interface"]), "shortDescription"), S(skill, "description"))
			rows = append(rows, M{"name": S(skill, "name"), "description": description, "source": source, "path": path, "editable": err == nil, "enabled": skill["enabled"] != false})
		}
	}
	sortManagedSkills(rows)
	return rows, nil
}

func relativeSkillPath(root, real string) (string, bool) {
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", false
	}
	rel, inside := fileRelativeWithin(resolved, real)
	return rel, inside && rel != "."
}
func (a *App) manageSkill(ctx context.Context, p, action string, b M) (any, error) {
	if action == "create" {
		name := S(b, "name")
		if !manageSkillName.MatchString(name) {
			return nil, errors.New("Invalid skill name")
		}
		root := manageSkillRoots(p)[0]
		if err := os.MkdirAll(root, 0700); err != nil {
			return nil, err
		}
		path := filepath.Join(root, name)
		if err := os.Mkdir(path, 0700); err != nil {
			return nil, err
		}
		file := filepath.Join(path, "SKILL.md")
		text := S(b, "text")
		if text == "" {
			description := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(S(b, "description"), "\r", " "), "\n", " "))
			if description == "" {
				os.Remove(path)
				return nil, errors.New("Please describe when to use this skill in the description")
			}
			text = "---\nname: " + name + "\ndescription: " + strconv.Quote(description) + "\n---\n\n" + strings.TrimSpace(S(b, "body")) + "\n"
		}
		return M{"path": file}, os.WriteFile(file, []byte(text), 0600)
	}
	if action == "enable" && p == "codex" {
		rows, e := a.manageSkills(ctx, p)
		if e != nil {
			return nil, e
		}
		requested, e := filepath.Abs(S(b, "path"))
		if e != nil {
			return nil, e
		}
		if !slices.ContainsFunc(rows, func(row M) bool {
			path, err := filepath.Abs(S(row, "path"))
			return err == nil && strings.EqualFold(path, requested)
		}) {
			return nil, errors.New("Skill not found")
		}
		_, e = a.manageCodex(ctx, "skills/config/write", M{"path": requested, "enabled": B(b, "enabled")})
		return nil, e
	}
	path, editable, err := manageSkillPath(p, S(b, "path"), action != "read")
	if err != nil {
		return nil, err
	}
	switch action {
	case "read":
		raw, err := os.ReadFile(path)
		return M{"path": path, "text": string(raw), "editable": editable}, err
	case "write":
		if !strings.HasPrefix(strings.ReplaceAll(S(b, "text"), "\r\n", "\n"), "---\n") {
			return nil, errors.New("Do not delete the leading name and description section")
		}
		return nil, manageWrite(path, S(b, "text"))
	case "delete":
		parent := filepath.Dir(path)
		for _, root := range manageSkillRoots(p) {
			real, e := filepath.EvalSymlinks(root)
			if e == nil && platformSameResource(filepath.Dir(parent), real) {
				return nil, os.RemoveAll(parent)
			}
		}
		return nil, errors.New("This skill cannot be deleted")
	case "enable":
		return nil, errors.New("This skill cannot be toggled")
	}
	return nil, errors.New("Invalid skill action")
}
func managePlugins(ctx context.Context, p string) (any, error) {
	v, err := manageRunJSON(ctx, p, "plugin", "list", "--json")
	if err != nil {
		return nil, err
	}
	if p == "claude" {
		market, err := manageRunJSON(ctx, p, "plugin", "marketplace", "list", "--json")
		if err != nil {
			return nil, err
		}
		installed := []M{}
		for _, row := range maps(v) {
			id := cmp.Or(S(row, "id"), S(row, "pluginId"))
			scope := cmp.Or(S(row, "scope"), "user")
			description := S(row, "description")
			if description == "" && S(row, "installPath") != "" {
				for _, name := range []string{filepath.Join(".claude-plugin", "plugin.json"), "plugin.json"} {
					if data, e := manageRead(filepath.Join(S(row, "installPath"), name)); e == nil && S(data, "description") != "" {
						description = S(data, "description")
						break
					}
				}
			}
			installed = append(installed, M{"id": id, "version": S(row, "version"), "scope": scope, "enabled": row["enabled"] != false, "description": description})
		}
		marketplaces := []M{}
		for _, row := range maps(market) {
			source := cmp.Or(S(row, "source"), S(row, "repo"), S(row, "url"), S(row, "path"))
			marketplaces = append(marketplaces, M{"name": S(row, "name"), "source": source})
		}
		return M{"installed": installed, "marketplaces": marketplaces}, nil
	}
	return managePluginRows(p, v), nil
}
func managePluginRows(p string, v any) []M {
	rows := maps(v)
	idField, listField := "id", "plugins"
	if p == "codex" {
		idField, listField = "pluginId", "installed"
	}
	if object, ok := v.(map[string]any); ok {
		rows = maps(object[listField])
	}
	outRows := []M{}
	for _, row := range rows {
		id := cmp.Or(S(row, idField), S(row, "name"))
		name := cmp.Or(S(row, "displayName"), S(row, "name"), id)
		source := cmp.Or(S(row, "source"), S(row, "marketplaceName"), S(row, "marketplace"))
		outRows = append(outRows, M{"id": id, "name": name, "description": S(row, "description"), "version": S(row, "version"), "enabled": row["enabled"] != false, "source": source, "canToggle": p != "codex"})
	}
	return outRows
}
func managePluginAction(ctx context.Context, p, action string, b M) (any, error) {
	if action != "install" && action != "uninstall" && action != "enable" && action != "disable" && action != "update" {
		return nil, errors.New("Invalid action")
	}
	id := S(b, "id")
	if err := manageArg(id); err != nil {
		return nil, err
	}
	verb := action
	if p == "codex" {
		verb = map[string]string{"install": "add", "uninstall": "remove"}[action]
		if verb == "" {
			return nil, errors.New("Codex plugins cannot be toggled from here")
		}
	}
	args := []string{"plugin", verb, id}
	accept := S(b, "acceptCommand")
	if p == "claude" {
		args = append(args, "--json")
		if scope := S(b, "scope"); scope != "" && action != "update" {
			if !validClaudeScope(scope) {
				return nil, errors.New("Invalid scope")
			}
			args = append(args, "-s", scope)
		}
		if accept != "" {
			if !manageConfirmationHash.MatchString(accept) {
				return nil, errors.New("Invalid confirmation mark")
			}
			args = append(args, "--accept-command", accept)
		}
	}
	out, err := manageRun(ctx, p, args...)
	if accept == "" {
		v := providerMap(manageJSON(out))
		if confirmation := managePluginConfirmation(providerMap(v["shownCommand"])); confirmation != nil {
			return M{"ok": false, "needsConfirm": confirmation, "message": "Review the installation command"}, nil
		}
	}
	if err != nil {
		return nil, err
	}
	return M{"ok": true, "message": strings.TrimSpace(out)}, nil
}

func managePluginConfirmation(shown M) M {
	hash := S(shown, "sha256")
	if hash == "" {
		return nil
	}
	command := cmp.Or(S(shown, "command"), S(shown, "text"))
	if command == "" {
		raw, _ := json.Marshal(shown)
		command = string(raw)
	}
	return M{"command": command, "sha256": hash}
}
