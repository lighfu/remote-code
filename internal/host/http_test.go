package host

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHTTPAuthRateLimitAppliesBeforeDecodingBody(t *testing.T) {
	a := testApp(t)
	h := a.Handler()
	send := func(authorization string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/api/history/codex/import", strings.NewReader("{"))
		r.RemoteAddr = "127.0.0.1:12345"
		r.Header.Set("Authorization", authorization)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for attempt := range 20 {
		if w := send("Bearer " + a.Config.Token + "-wrong"); w.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d returned %d %s", attempt, w.Code, w.Body)
		}
	}
	if w := send("Bearer " + a.Config.Token); w.Code != http.StatusTooManyRequests {
		t.Fatalf("valid token from a throttled client returned %d %s", w.Code, w.Body)
	}
}

func TestHTTPPathLookupPreservesRequestValidationOrder(t *testing.T) {
	a := testApp(t)
	for _, tc := range []struct {
		path, message string
		status        int
	}{
		{"/api/history/unknown/import", "Failed to parse JSON", http.StatusBadRequest},
		{"/api/sessions/missing/messages", "Failed to parse JSON", http.StatusBadRequest},
		{"/api/sessions/missing/project/file", "Session not found", http.StatusNotFound},
	} {
		w := testRequest(a, http.MethodPost, tc.path, "{")
		var result M
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != tc.status || S(result, "error") != tc.message {
			t.Errorf("%s returned %d %s, want %d %q", tc.path, w.Code, w.Body, tc.status, tc.message)
		}
	}
}

func TestDesktopInputJSONPreservesStatusAndTrailingError(t *testing.T) {
	oversized := `{"text":"` + strings.Repeat("x", desktopInputBodyLimit) + `"}`
	for _, tc := range []struct {
		name, body, message string
		status              int
	}{
		{"invalid object", `[]`, "Expected a desktop input object", http.StatusBadRequest},
		{"oversized object", oversized, "Desktop input is too large", http.StatusRequestEntityTooLarge},
		{"trailing data", `{} {}`, "Unexpected data after desktop input", http.StatusBadRequest},
		{"oversized trailing data", `{} ` + oversized, "Unexpected data after desktop input", http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/api/desktop/input", strings.NewReader(tc.body))
			w := httptest.NewRecorder()
			_, err := readDesktopInput(w, r)
			if err == nil {
				t.Fatal("accepted invalid input")
			}
			apiError(w, err)
			var body M
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != tc.status || S(body, "error") != tc.message {
				t.Fatalf("returned %d %s, want %d %q", w.Code, w.Body, tc.status, tc.message)
			}
		})
	}
}
