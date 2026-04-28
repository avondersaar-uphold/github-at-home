//go:build localdev

package web

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/nektos/github-at-home/internal/store"
)

func TestDashboardRenders(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()

	rec := doGet(t, srv.Mux(), "/")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	assertContains(t, body, "Dashboard")
	assertContains(t, body, "github-at-home")
}

func TestReposPageRenders(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()

	rec := doGet(t, srv.Mux(), "/repos")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	assertContains(t, rec.Body.String(), "Repositories")
}

func TestRunnersPageRenders(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()

	rec := doGet(t, srv.Mux(), "/runners")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	assertContains(t, rec.Body.String(), "Runners")
}

func TestUsersPageRenders(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()

	rec := doGet(t, srv.Mux(), "/users")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	assertContains(t, body, "Users")
	// The users page should have the add-user form
	assertContains(t, body, `name="name"`)
}

func TestUserDetailRenders(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()

	// Create a user first
	user := &store.User{Name: "alice", CreatedAt: time.Now()}
	if err := srv.store.SaveUser(user); err != nil {
		t.Fatalf("save user: %v", err)
	}

	rec := doGet(t, srv.Mux(), "/users/alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	assertContains(t, body, "alice")
	assertContains(t, body, "SSH Keys")
}

func TestUserDetailShowsSSHKeyForm(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()

	user := &store.User{Name: "bob", CreatedAt: time.Now()}
	if err := srv.store.SaveUser(user); err != nil {
		t.Fatalf("save user: %v", err)
	}

	rec := doGet(t, srv.Mux(), "/users/bob")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()

	// This is the key test — verifies the SSH key form is actually rendered.
	// The original bug caused all pages to render the same "content" block.
	assertContains(t, body, `action="/users/bob/keys"`)
	assertContains(t, body, `id="key_name"`)
	assertContains(t, body, `id="public_key"`)
	assertContains(t, body, "Add Key")
}

func TestAddUser(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()
	mux := srv.Mux()

	rec := doPost(t, mux, "/users", url.Values{"name": {"carol"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect, got %d", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/users/carol" {
		t.Fatalf("expected redirect to /users/carol, got %q", loc)
	}

	// Verify user appears in list
	rec = doGet(t, mux, "/users")
	assertContains(t, rec.Body.String(), "carol")
}

func TestAddSSHKey(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()
	mux := srv.Mux()

	// Create user
	user := &store.User{Name: "dave", CreatedAt: time.Now()}
	if err := srv.store.SaveUser(user); err != nil {
		t.Fatalf("save user: %v", err)
	}

	// Add a key
	rec := doPost(t, mux, "/users/dave/keys", url.Values{
		"key_name":   {"laptop"},
		"public_key": {"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI test@host"},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect, got %d", rec.Code)
	}

	// Verify key appears on detail page
	rec = doGet(t, mux, "/users/dave")
	body := rec.Body.String()
	assertContains(t, body, "laptop")
	assertContains(t, body, "ssh-ed25519")
}

func TestDeleteUser(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()
	mux := srv.Mux()

	user := &store.User{Name: "eve", CreatedAt: time.Now()}
	if err := srv.store.SaveUser(user); err != nil {
		t.Fatalf("save user: %v", err)
	}

	rec := doDelete(t, mux, "/users/eve")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	// Verify user is gone
	rec = doGet(t, mux, "/users/eve")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 after deletion, got %d", rec.Code)
	}
}

func TestUserDetailNotFound(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()

	rec := doGet(t, srv.Mux(), "/users/nonexistent")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}
}

func TestEachPageHasUniqueContent(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()
	mux := srv.Mux()

	// Create a user so user_detail can render
	user := &store.User{Name: "testuser", CreatedAt: time.Now()}
	if err := srv.store.SaveUser(user); err != nil {
		t.Fatalf("save user: %v", err)
	}

	pages := []struct {
		path     string
		contains string
	}{
		{"/", "Dashboard"},
		{"/repos", "Repositories"},
		{"/runners", "Runners"},
		{"/users", "Users"},
		{"/users/testuser", "SSH Keys"},
	}

	for _, p := range pages {
		t.Run(p.path, func(t *testing.T) {
			rec := doGet(t, mux, p.path)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s: expected 200, got %d", p.path, rec.Code)
			}
			assertContains(t, rec.Body.String(), p.contains)
		})
	}
}
