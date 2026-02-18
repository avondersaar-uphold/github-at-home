package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
)

type csrfContextKey struct{}

// csrfTokenFromContext retrieves the CSRF token stored in the request context.
func csrfTokenFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(csrfContextKey{}).(string); ok {
		return v
	}
	return ""
}

// csrfMiddleware implements double-submit cookie CSRF protection.
// On every request it ensures a csrf_token cookie is set. On mutating
// methods (POST, DELETE, PUT, PATCH) it validates that the submitted
// token (form field or header) matches the cookie value.
func (s *Server) csrfMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Read or generate token.
		var token string
		if c, err := r.Cookie("csrf_token"); err == nil && c.Value != "" {
			token = c.Value
		} else {
			b := make([]byte, 32)
			if _, err := rand.Read(b); err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			token = hex.EncodeToString(b)
		}

		// Always (re-)set the cookie so it's present for JS and forms.
		http.SetCookie(w, &http.Cookie{
			Name:     "csrf_token",
			Value:    token,
			Path:     "/",
			HttpOnly: false, // JS needs to read it for HTMX header
			SameSite: http.SameSiteStrictMode,
		})

		// Store token in context for template rendering.
		ctx := context.WithValue(r.Context(), csrfContextKey{}, token)
		r = r.WithContext(ctx)

		// Validate on mutating methods.
		switch r.Method {
		case http.MethodPost, http.MethodDelete, http.MethodPut, http.MethodPatch:
			submitted := r.FormValue("csrf_token")
			if submitted == "" {
				submitted = r.Header.Get("X-CSRF-Token")
			}
			if submitted == "" || submitted != token {
				http.Error(w, "CSRF token mismatch", http.StatusForbidden)
				return
			}
		}

		next.ServeHTTP(w, r)
	})
}
