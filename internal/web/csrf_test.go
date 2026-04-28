//go:build localdev

package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/nektos/github-at-home/internal/store"
)

func TestCSRFCookieSetOnGET(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()
	h := srv.Mux()

	rec := doGet(t, h, "/")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	var found bool
	for _, c := range rec.Result().Cookies() {
		if c.Name == "csrf_token" {
			found = true
			if len(c.Value) != 64 { // 32 bytes hex-encoded
				t.Errorf("expected 64-char hex token, got %d chars", len(c.Value))
			}
			if c.SameSite != http.SameSiteStrictMode {
				t.Errorf("expected SameSite=Strict")
			}
		}
	}
	if !found {
		t.Fatal("csrf_token cookie not set on GET")
	}
}

func TestCSRFRejectsMissingToken(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()
	h := srv.Mux()

	// POST without any CSRF token — should be rejected.
	form := url.Values{"name": {"attacker"}}
	req := httptest.NewRequest(http.MethodPost, "/users", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}
}

func TestCSRFRejectsMismatchedToken(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()
	h := srv.Mux()

	// Get a valid token from the cookie.
	token := getCSRFToken(t, h)

	// POST with a different token in the form field than the cookie.
	form := url.Values{"name": {"attacker"}, "csrf_token": {"wrong-token"}}
	req := httptest.NewRequest(http.MethodPost, "/users", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "csrf_token", Value: token})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}
}

func TestCSRFAcceptsValidFormToken(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()
	h := srv.Mux()

	// POST with matching csrf_token in both cookie and form field.
	rec := doPost(t, h, "/users", url.Values{"name": {"legitimate"}})
	// Should be a redirect (303) on success, not 403.
	if rec.Code == http.StatusForbidden {
		t.Fatal("CSRF rejected a valid token")
	}
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303, got %d", rec.Code)
	}
}

func TestCSRFAcceptsValidHeaderToken(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()
	h := srv.Mux()

	// Create a user to delete.
	user := &store.User{Name: "todelete"}
	if err := srv.store.SaveUser(user); err != nil {
		t.Fatal(err)
	}

	// DELETE with matching X-CSRF-Token header and cookie.
	rec := doDelete(t, h, "/users/todelete")
	if rec.Code == http.StatusForbidden {
		t.Fatal("CSRF rejected a valid header token")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
}

func TestCSRFDeleteRejectsMissingToken(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()
	h := srv.Mux()

	// Create a user to attempt to delete.
	user := &store.User{Name: "victim"}
	if err := srv.store.SaveUser(user); err != nil {
		t.Fatal(err)
	}

	// DELETE without any CSRF token.
	req := httptest.NewRequest(http.MethodDelete, "/users/victim", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}
}
