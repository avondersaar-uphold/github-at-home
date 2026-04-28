//go:build localdev

package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nektos/github-at-home/internal/bus"
	"github.com/nektos/github-at-home/internal/store"
)

// newTestServer creates a web.Server backed by a temp bbolt DB.
// Returns the server and a cleanup function.
func newTestServer(t *testing.T) (*Server, func()) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	st, err := store.Open(store.Config{LocalDevPath: dbPath})
	if err != nil {
		t.Fatalf("create test store: %v", err)
	}
	b := bus.NewMem()
	broker := NewLogBroker(b)
	srv := NewServer(st, nil, broker)
	cleanup := func() { _ = b.Close(); st.Close() }
	return srv, cleanup
}

// doGet performs a GET request against the handler and returns the recorder.
func doGet(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// getCSRFToken performs a GET to "/" to obtain the csrf_token cookie value.
func getCSRFToken(t *testing.T, h http.Handler) string {
	t.Helper()
	rec := doGet(t, h, "/")
	for _, c := range rec.Result().Cookies() {
		if c.Name == "csrf_token" {
			return c.Value
		}
	}
	t.Fatal("csrf_token cookie not set on GET /")
	return ""
}

// doPost performs a POST request with form data including the CSRF token.
func doPost(t *testing.T, h http.Handler, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	token := getCSRFToken(t, h)
	form.Set("csrf_token", token)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "csrf_token", Value: token})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// doDelete performs a DELETE request with the CSRF token header.
func doDelete(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	token := getCSRFToken(t, h)
	req := httptest.NewRequest(http.MethodDelete, path, nil)
	req.Header.Set("X-CSRF-Token", token)
	req.AddCookie(&http.Cookie{Name: "csrf_token", Value: token})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// assertContains checks that body contains substr.
func assertContains(t *testing.T, body, substr string) {
	t.Helper()
	if !strings.Contains(body, substr) {
		t.Errorf("expected body to contain %q, got:\n%s", substr, body[:min(len(body), 500)])
	}
}
