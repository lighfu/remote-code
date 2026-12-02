package host

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type manageRPCFixture struct {
	responses map[string]M
	last      M
}

func (p *manageRPCFixture) Available() bool { return true }
func (p *manageRPCFixture) Close() error    { return nil }
func (p *manageRPCFixture) Do(_ context.Context, action string, _ *Record, m M) (any, error) {
	if action == "manageRequest" {
		p.last = m
		return p.responses[S(m, "method")], nil
	}
	return nil, nil
}

func TestControlPathsCountsLiveSessionsPerProvider(t *testing.T) {
	a := testApp(t)
	a.Store.Create(M{"provider": "claude", "live": true})
	a.Store.Create(M{"provider": "claude", "live": true})
	a.Store.Create(M{"provider": "claude", "status": "running"})
	a.Store.Create(M{"provider": "codex", "live": true})
	a.Store.Create(M{"provider": "antigravity", "status": "waiting"})
	response := testRequest(a, http.MethodGet, "/api/control-paths", "")
	result, err := decodeJSON[M](response.Body.Bytes(), nil)
	if response.Code != http.StatusOK || err != nil {
		t.Fatalf("control paths response %d: %s (%v)", response.Code, response.Body, err)
	}
	want := map[string]float64{"claude": 2, "codex": 1, "antigravity": 0}
	for _, provider := range maps(result["providers"]) {
		name := S(provider, "id")
		modes := maps(provider["modes"])
		if len(modes) == 0 {
			t.Fatalf("%s has no control modes", name)
		}
		for _, mode := range modes {
			if got, ok := mode["activeSessions"].(float64); !ok || got != want[name] {
				t.Fatalf("%s %s active sessions = %v, want %.0f", name, S(mode, "id"), mode["activeSessions"], want[name])
			}
		}
		delete(want, name)
	}
	if len(want) != 0 {
		t.Fatalf("providers absent from response: %v", want)
	}
}

func TestManagePluginWireShapes(t *testing.T) {
	codex := managePluginRows("codex", M{"installed": []M{{"pluginId": "example@market", "name": "Example", "version": "1.0", "enabled": false, "marketplaceName": "market"}}})
	if len(codex) != 1 || S(codex[0], "id") != "example@market" || B(codex[0], "enabled") || B(codex[0], "canToggle") {
		t.Fatalf("unexpected codex row: %v", codex)
	}
	agy := managePluginRows("antigravity", M{"plugins": []M{{"name": "example", "displayName": "Example"}}})
	if len(agy) != 1 || S(agy[0], "id") != "example" || S(agy[0], "name") != "Example" || !B(agy[0], "canToggle") {
		t.Fatalf("unexpected agy row: %v", agy)
	}
	if got := managePluginRows("antigravity", nil); got == nil {
		t.Fatal("empty list must encode []")
	}
}

func TestManageClaudePluginConfirmationSupportsLegacyText(t *testing.T) {
	const command = "echo plugin"
	hash := strings.Repeat("1", 64)
	confirmed := managePluginConfirmation(M{"text": command, "sha256": hash})
	if S(confirmed, "command") != command || S(confirmed, "sha256") != hash {
		t.Fatalf("legacy preview lost: %v", confirmed)
	}
}

func TestManageSkillRoundTripPreservesBody(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	a := testApp(t)
	v, e := a.manageSkill(context.Background(), "claude", "create", M{"name": "round-trip", "description": "A: quoted description", "body": "Use this complete body.\nSecond line."})
	if e != nil {
		t.Fatal(e)
	}
	m, _ := v.(map[string]any)
	path := S(m, "path")
	raw, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(string(raw), "Use this complete body.\nSecond line.") {
		t.Fatal("body lost")
	}
	name, description := manageSkillFrontmatter(string(raw))
	if name != "round-trip" || description != "A: quoted description" {
		t.Fatalf("frontmatter: %s / %s", name, description)
	}
	rows := manageSkills("claude")
	if len(rows) != 1 || S(rows[0], "description") != description {
		t.Fatal("description missing")
	}
	if _, e = a.manageSkill(context.Background(), "claude", "write", M{"path": path, "text": "lost frontmatter"}); e == nil {
		t.Fatal("removed metadata")
	}
	if _, e = a.manageSkill(context.Background(), "claude", "delete", M{"path": path}); e != nil {
		t.Fatal(e)
	}
	if _, e = os.Stat(filepath.Dir(path)); !os.IsNotExist(e) {
		t.Fatal("skill directory left behind")
	}
}

func TestManageMCPMasksUnknownEnvironmentAndHeaders(t *testing.T) {
	value := M{"command": "tool", "env": M{"CUSTOM_VALUE": "sensitive", "nested": M{"x": "sensitive2"}}, "http_headers": M{"X-Custom": "private"}, "args": []any{"normal"}}
	masked := manageMaskDeep(value, false)
	raw, _ := json.Marshal(masked)
	if strings.Contains(string(raw), "sensitive") || strings.Contains(string(raw), "private") || !strings.Contains(string(raw), "normal") {
		t.Fatalf("secret masking failed: %s", raw)
	}
	if S(value["env"].(M), "CUSTOM_VALUE") != "sensitive" {
		t.Fatal("masking mutated original")
	}
}

func TestManageMCPAddUsesProviderTransportArguments(t *testing.T) {
	const endpoint = "https://example.test/mcp"
	for _, tc := range []struct {
		name, provider string
		body           M
		want           []string
		wantError      string
	}{
		{"claude default stdio", "claude", M{"command": "tool"}, []string{"mcp", "add-json", "demo", `{"args":null,"command":"tool","env":null,"type":"stdio"}`, "-s", "user"}, ""},
		{"claude project http", "claude", M{"transport": "http", "scope": "project", "url": endpoint}, []string{"mcp", "add-json", "demo", `{"headers":null,"type":"http","url":"https://example.test/mcp"}`, "-s", "project"}, ""},
		{"codex stdio flags", "codex", M{"command": "tool", "args": []any{"--quiet"}, "env": M{"MODE": "test"}}, []string{"mcp", "add", "--env", "MODE=test", "demo", "--", "tool", "--quiet"}, ""},
		{"codex http flags", "codex", M{"transport": "http", "url": endpoint}, []string{"mcp", "add", "demo", "--url", endpoint}, ""},
		{"codex header configuration", "codex", M{"transport": "http", "url": endpoint, "headers": M{"X-Example": "value"}}, nil, "Configure Codex HTTP MCP headers in PC config.toml"},
		{"antigravity header flags", "antigravity", M{"transport": "http", "url": endpoint, "headers": M{"X-Example": "value"}}, []string{"mcp", "add", "--header", "X-Example: value", "--type", "http", "demo", endpoint}, ""},
		{"antigravity invalid header", "antigravity", M{"transport": "http", "url": endpoint, "headers": M{"X-Example": "one\r\ntwo"}}, nil, "Invalid MCP header"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := manageMCPAddArgs(tc.provider, "demo", tc.body)
			message := ""
			if err != nil {
				message = err.Error()
			}
			if message != tc.wantError || !slices.Equal(got, tc.want) {
				t.Fatalf("args = %q, err = %v, want %q and %q", got, err, tc.want, tc.wantError)
			}
		})
	}
}

func TestManageCodexSettingsUseEffectiveRPCConfig(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	a := testApp(t)
	fixture := &manageRPCFixture{responses: map[string]M{"config/read": {"config": M{"model": "effective-model", "model_reasoning_effort": "high"}}}}
	a.Providers["codex"] = fixture
	response := testRequest(a, "GET", "/api/manage/codex/settings", "")
	if response.Code != 200 {
		t.Fatal(response.Body.String())
	}
	var result M
	json.Unmarshal(response.Body.Bytes(), &result)
	found := false
	for _, field := range maps(result["fields"]) {
		if S(field, "key") == "model" {
			found = S(field, "value") == "effective-model"
		}
	}
	if !found {
		t.Fatal("effective config lost")
	}
	if S(fixture.last, "method") != "config/read" {
		t.Fatal("wrong RPC method")
	}
	response = testRequest(a, http.MethodPost, "/api/manage/codex/settings/set", `{"key":"model","value":"updated-model"}`)
	params := providerMap(fixture.last["params"])
	if response.Code != http.StatusOK || S(fixture.last, "method") != "config/value/write" || S(params, "keyPath") != "model" || S(params, "value") != "updated-model" || S(params, "mergeStrategy") != "replace" {
		t.Fatalf("unexpected settings write: HTTP %d, request %v", response.Code, fixture.last)
	}
}

func TestManageSettingsSetValidatesBeforeReadingAndPreservesOtherKeys(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	app := testApp(t)
	path := filepath.Join(dir, "settings.json")
	set := func(body string) *httptest.ResponseRecorder {
		return testRequest(app, http.MethodPost, "/api/manage/claude/settings/set", body)
	}
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if response := set(`{"key":"immutable-field","value":"test"}`); response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "Immutable setting: immutable-field") {
		t.Fatalf("invalid field must be rejected before reading the file: HTTP %d %s", response.Code, response.Body)
	}
	original := `{"model":"previous","preserve":true}`
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	if response := set(`{"key":"model","value":"updated"}`); response.Code != http.StatusOK {
		t.Fatalf("settings write failed: HTTP %d %s", response.Code, response.Body)
	}
	saved, err := manageRead(path)
	if err != nil || S(saved, "model") != "updated" || !B(saved, "preserve") {
		t.Fatalf("unexpected saved settings %v, error %v", saved, err)
	}
	if backup, err := os.ReadFile(path + ".remote-code.bak"); err != nil || string(backup) != original {
		t.Fatalf("settings backup differs: %q, %v", backup, err)
	}
}

func TestManageRawSettingsPreserveJSONAndTOMLValidation(t *testing.T) {
	for _, tc := range []struct{ name, original, invalid string }{
		{"settings.json", `["legacy"]`, `{"unclosed":`},
		{"config.toml", "model = 'default'\n", "[unclosed"},
	} {
		path := filepath.Join(t.TempDir(), tc.name)
		if err := manageWrite(path, tc.original); err != nil {
			t.Fatalf("%s rejected valid raw settings: %v", tc.name, err)
		}
		if err := manageWrite(path, tc.invalid); err == nil {
			t.Fatalf("%s accepted invalid raw settings", tc.name)
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != tc.original {
			t.Fatalf("%s after validation failure: %q, %v", tc.name, data, err)
		}
		if _, err := os.Stat(path + ".remote-code.bak"); !os.IsNotExist(err) {
			t.Fatalf("%s made a backup before validating: %v", tc.name, err)
		}
	}
}

func TestManageEmptySettingsStillRequireValidationAndBackup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := manageRead(path); err == nil {
		t.Fatal("empty settings were treated as missing")
	}
	if err := manageWrite(path, "{}"); err != nil {
		t.Fatal(err)
	}
	if backup, err := os.Stat(path + ".remote-code.bak"); err != nil || backup.Size() != 0 {
		t.Fatalf("expected an empty backup, got %v, %v", backup, err)
	}
}

func TestManageInstalledPluginSkillsRemainReadonly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	plugin := filepath.Join(home, "plugins", "cache", "example", "1.0.0")
	skill := filepath.Join(plugin, "skills", "example", "SKILL.md")
	if e := os.MkdirAll(filepath.Dir(skill), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(skill, []byte("---\nname: example\ndescription: Installed skill\n---\n"), 0600); e != nil {
		t.Fatal(e)
	}
	registry := M{"version": 2, "plugins": M{"example@market": []M{{"installPath": plugin}}}}
	if e := atomicJSON(filepath.Join(home, "plugins", "installed_plugins.json"), registry); e != nil {
		t.Fatal(e)
	}
	rows := manageSkills("claude")
	found := false
	for _, row := range rows {
		if S(row, "path") == skill {
			found = true
			if B(row, "editable") {
				t.Fatal("plugin skill is writable")
			}
		}
	}
	if !found {
		t.Fatal("installed plugin skill missing")
	}
	want, err := filepath.EvalSymlinks(skill)
	if err != nil {
		t.Fatal(err)
	}
	if full, editable, e := manageSkillPath("claude", skill, false); e != nil || full != want || editable {
		t.Fatalf("readonly skill path = %q, editable = %t, error = %v, want %q", full, editable, e, want)
	}
	if _, _, e := manageSkillPath("claude", skill, true); e == nil {
		t.Fatal("readonly plugin skill accepted for modification")
	}
}
