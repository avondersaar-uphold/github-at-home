package gitserver

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/nektos/github-at-home/internal/store"
	log "github.com/sirupsen/logrus"
)

// PushHandler is called when a push is detected on a repo.
type PushHandler func(repoName string, pushes []PushInfo)

// Server serves git repos over HTTP using git-http-backend.
type Server struct {
	reposDir     string
	store        store.Backend
	pushHandler  PushHandler
	internalPort int
	httpServer   *http.Server
}

// NewServer creates a new git HTTP server.
func NewServer(reposDir string, st store.Backend, handler PushHandler) *Server {
	return &Server{
		reposDir:     reposDir,
		store:        st,
		pushHandler:  handler,
		internalPort: 9999,
	}
}

// ListenAndServe starts the git HTTP server.
func (s *Server) ListenAndServe(addr string) error {
	mux := http.NewServeMux()

	// Internal post-receive callback
	mux.HandleFunc("POST /internal/post-receive", s.handlePostReceive)

	// Git HTTP backend for all repo requests
	mux.HandleFunc("/{repo}", s.handleGitRequest)
	mux.HandleFunc("/{repo}/{path...}", s.handleGitRequest)

	s.httpServer = &http.Server{
		Addr:    addr,
		Handler: mux,
	}

	log.WithField("addr", addr).Info("git HTTP server starting")
	return s.httpServer.ListenAndServe()
}

// Shutdown gracefully stops the server.
func (s *Server) Shutdown(ctx context.Context) error {
	if s.httpServer != nil {
		return s.httpServer.Shutdown(ctx)
	}
	return nil
}

// handleGitRequest routes git HTTP requests to git-http-backend.
func (s *Server) handleGitRequest(w http.ResponseWriter, r *http.Request) {
	// Extract repo name from URL: /myrepo.git/... -> myrepo
	pathParts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 2)
	if len(pathParts) == 0 {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	repoName := pathParts[0]
	repoName = strings.TrimSuffix(repoName, ".git")

	repoPath := filepath.Join(s.reposDir, repoName+".git")

	// Auto-create bare repo on first push
	if _, err := os.Stat(repoPath); os.IsNotExist(err) {
		if err := s.ensureRepo(repoName, repoPath); err != nil {
			log.WithError(err).Error("failed to create repo")
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
	}

	// Find git-http-backend
	gitBackend := findGitHTTPBackend()
	if gitBackend == "" {
		http.Error(w, "git-http-backend not found", http.StatusInternalServerError)
		return
	}

	// Remaining path after repo name
	pathInfo := ""
	if len(pathParts) > 1 {
		pathInfo = "/" + pathParts[1]
	}

	handler := &cgi.Handler{
		Path: gitBackend,
		Dir:  s.reposDir,
		Env: []string{
			"GIT_PROJECT_ROOT=" + s.reposDir,
			"GIT_HTTP_EXPORT_ALL=1",
			"PATH_INFO=/" + repoName + ".git" + pathInfo,
		},
	}

	handler.ServeHTTP(w, r)
}

// handlePostReceive handles the internal callback from post-receive hooks.
func (s *Server) handlePostReceive(w http.ResponseWriter, r *http.Request) {
	repoName := r.FormValue("repo")
	if repoName == "" {
		http.Error(w, "missing repo", http.StatusBadRequest)
		return
	}

	// Parse the post-receive data from the body, then drop any
	// (repo, ref, new_sha) tuple we've already dispatched for. This is the
	// edge dedupe — a client retry, replica overlap, or hook double-fire
	// hits store.RecordPushEvent and is filtered before reaching the
	// scheduler. Manual UI/CLI re-runs go through a different scheduler
	// entry point and intentionally bypass this guard.
	var pushes []PushInfo
	scanner := bufio.NewScanner(r.Body)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		push, err := ParsePostReceive(line)
		if err != nil {
			log.WithError(err).Warn("parse post-receive line")
			continue
		}
		push.RepoName = repoName

		if s.store != nil {
			fresh, err := s.store.RecordPushEvent(repoName, push.Ref, push.NewSHA)
			if err != nil {
				// Fail open: a dedupe-store outage shouldn't drop pushes on
				// the floor, but we do log loudly so it's visible.
				log.WithError(err).WithFields(log.Fields{
					"repo": repoName,
					"ref":  push.Ref,
					"sha":  push.NewSHA,
				}).Warn("record push event failed; dispatching anyway")
			} else if !fresh {
				log.WithFields(log.Fields{
					"repo": repoName,
					"ref":  push.Ref,
					"sha":  push.NewSHA,
				}).Info("duplicate push event, skipping dispatch")
				continue
			}
		}

		pushes = append(pushes, *push)
	}

	if len(pushes) > 0 && s.pushHandler != nil {
		go s.pushHandler(repoName, pushes)
	}

	w.WriteHeader(http.StatusOK)
}

// ensureRepo creates a bare repo and installs the post-receive hook.
func (s *Server) ensureRepo(repoName, repoPath string) error {
	cmd := exec.Command("git", "init", "--bare", repoPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git init --bare: %s: %w", out, err)
	}

	// Install post-receive hook
	hookDir := filepath.Join(repoPath, "hooks")
	hookPath := filepath.Join(hookDir, "post-receive")

	hookScript := fmt.Sprintf(`#!/bin/sh
# github-at-home post-receive hook
while read oldrev newrev refname; do
  curl -s -X POST "http://127.0.0.1:%d/internal/post-receive?repo=%s" \
    -d "$oldrev $newrev $refname"
done
`, s.internalPort, repoName)

	if err := os.WriteFile(hookPath, []byte(hookScript), 0o755); err != nil {
		return fmt.Errorf("install post-receive hook: %w", err)
	}

	// Save repo record
	if s.store != nil {
		_ = s.store.SaveRepo(&store.RepoRecord{
			Name:          repoName,
			DefaultBranch: "main",
			TriggerAuto:   true,
		})
	}

	log.WithFields(log.Fields{
		"repo": repoName,
		"path": repoPath,
	}).Info("created bare repo")

	return nil
}

// SetInternalPort sets the port for internal callbacks (must match git HTTP addr).
func (s *Server) SetInternalPort(port int) {
	s.internalPort = port
}

// findGitHTTPBackend locates the git-http-backend binary.
func findGitHTTPBackend() string {
	// Common locations
	candidates := []string{
		"/usr/lib/git-core/git-http-backend",
		"/usr/libexec/git-core/git-http-backend",
		"/opt/homebrew/libexec/git-core/git-http-backend",
		"/usr/local/libexec/git-core/git-http-backend",
	}
	for _, path := range candidates {
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	// Try to find via git --exec-path
	cmd := exec.Command("git", "--exec-path")
	if out, err := cmd.Output(); err == nil {
		path := filepath.Join(strings.TrimSpace(string(out)), "git-http-backend")
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	return ""
}

// RepoPath returns the filesystem path for a repo name.
func (s *Server) RepoPath(repoName string) string {
	return filepath.Join(s.reposDir, repoName+".git")
}

// ReposDir returns the base directory for all repos.
func (s *Server) ReposDir() string {
	return s.reposDir
}
