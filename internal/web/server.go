package web

import (
	"embed"
	"fmt"
	"html/template"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/nektos/github-at-home/internal/scheduler"
	"github.com/nektos/github-at-home/internal/store"
	log "github.com/sirupsen/logrus"
)

//go:embed templates/*.html
var templateFS embed.FS

// Server serves the web UI.
type Server struct {
	store      store.Backend
	scheduler  *scheduler.Scheduler
	broker     *LogBroker
	base       *template.Template
	funcMap    template.FuncMap
	templateFS embed.FS
}

// NewServer creates a new web UI server.
func NewServer(st store.Backend, sched *scheduler.Scheduler, broker *LogBroker) *Server {
	funcMap := template.FuncMap{
		"timeAgo": timeAgo,
		"shortSHA": func(s string) string {
			if len(s) > 7 {
				return s[:7]
			}
			return s
		},
		"statusClass": func(s string) string {
			switch s {
			case "success", "complete", "hooks_complete":
				return "status-success"
			case "failure", "error", "hooks_failed":
				return "status-failure"
			case "running", "hooks_running":
				return "status-running"
			case "pending", "queued", "assigned":
				return "status-pending"
			case "pending_approval":
				return "status-approval"
			case "cancelled":
				return "status-cancelled"
			default:
				return ""
			}
		},
	}

	base := template.Must(template.New("").Funcs(funcMap).ParseFS(templateFS, "templates/base.html"))

	return &Server{
		store:      st,
		scheduler:  sched,
		broker:     broker,
		base:       base,
		funcMap:    funcMap,
		templateFS: templateFS,
	}
}

// Mux returns the HTTP handler with all routes registered, wrapped in CSRF middleware.
func (s *Server) Mux() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /", s.handleDashboard)
	mux.HandleFunc("GET /runs/{id}", s.handleRunDetail)
	mux.HandleFunc("GET /jobs/{id}", s.handleJobDetail)
	mux.HandleFunc("GET /jobs/{id}/logs/sse", s.handleJobLogsSSE)
	mux.HandleFunc("POST /jobs/{id}/approve", s.handleApproveJob)
	mux.HandleFunc("POST /jobs/{id}/reject", s.handleRejectJob)
	mux.HandleFunc("GET /repos", s.handleRepos)
	mux.HandleFunc("GET /runners", s.handleRunners)
	mux.HandleFunc("GET /users", s.handleUsers)
	mux.HandleFunc("GET /users/{name}", s.handleUserDetail)
	mux.HandleFunc("POST /users", s.handleCreateUser)
	mux.HandleFunc("POST /users/{name}/keys", s.handleAddKey)
	mux.HandleFunc("DELETE /users/{name}/keys/{fingerprint}", s.handleDeleteKey)
	mux.HandleFunc("DELETE /users/{name}", s.handleDeleteUser)

	return s.csrfMiddleware(mux)
}

func (s *Server) ListenAndServe(addr string) error {
	log.WithField("addr", addr).Info("web UI starting")
	return http.ListenAndServe(addr, s.Mux())
}

// handleDashboard renders the main dashboard with recent runs.
func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	runs, _ := s.store.ListRuns(nil)
	sort.Slice(runs, func(i, j int) bool {
		return runs[i].CreatedAt.After(runs[j].CreatedAt)
	})
	if len(runs) > 50 {
		runs = runs[:50]
	}

	s.render(w, r, "dashboard.html", map[string]any{
		"Runs":  runs,
		"Title": "Dashboard",
	})
}

// handleRunDetail renders a single run with all its jobs.
func (s *Server) handleRunDetail(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("id")
	run, err := s.store.GetRun(runID)
	if err != nil {
		http.Error(w, "run not found", http.StatusNotFound)
		return
	}

	var jobs []*store.Job
	for _, jobID := range run.JobIDs {
		job, err := s.store.GetJob(jobID)
		if err == nil {
			jobs = append(jobs, job)
		}
	}

	s.render(w, r, "run_detail.html", map[string]any{
		"Run":   run,
		"Jobs":  jobs,
		"Title": "Run " + runID[:8],
	})
}

// handleJobDetail renders a single job with live log area.
func (s *Server) handleJobDetail(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("id")
	job, err := s.store.GetJob(jobID)
	if err != nil {
		http.Error(w, "job not found", http.StatusNotFound)
		return
	}

	s.render(w, r, "job_detail.html", map[string]any{
		"Job":   job,
		"Title": "Job " + job.JobName,
	})
}

// handleJobLogsSSE streams job logs via Server-Sent Events.
func (s *Server) handleJobLogsSSE(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("id")

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	// Send existing logs first
	entries, _ := s.store.GetJobLogs(jobID)
	for _, e := range entries {
		fmt.Fprintf(w, "data: <div class=\"log-line\"><span class=\"log-ts\">%s</span> %s</div>\n\n",
			e.Timestamp.Format("15:04:05"), template.HTMLEscapeString(e.Message))
	}
	flusher.Flush()

	// Subscribe for live logs
	ch := s.broker.Subscribe(jobID)
	defer s.broker.Unsubscribe(jobID, ch)

	for {
		select {
		case entry, ok := <-ch:
			if !ok {
				return
			}
			fmt.Fprintf(w, "data: <div class=\"log-line\"><span class=\"log-ts\">%s</span> %s</div>\n\n",
				entry.Timestamp.Format("15:04:05"), template.HTMLEscapeString(entry.Message))
			flusher.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

// handleApproveJob approves a pending job.
func (s *Server) handleApproveJob(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("id")
	if err := s.scheduler.ApproveJob(jobID); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/jobs/"+jobID, http.StatusSeeOther)
}

// handleRejectJob rejects a pending job.
func (s *Server) handleRejectJob(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("id")
	reason := r.FormValue("reason")
	if err := s.scheduler.RejectJob(jobID, reason); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/jobs/"+jobID, http.StatusSeeOther)
}

// handleRepos lists hosted repos.
func (s *Server) handleRepos(w http.ResponseWriter, r *http.Request) {
	repos, _ := s.store.ListRepos()
	s.render(w, r, "repos.html", map[string]any{
		"Repos": repos,
		"Title": "Repositories",
	})
}

// handleRunners lists active workers.
func (s *Server) handleRunners(w http.ResponseWriter, r *http.Request) {
	runners, _ := s.store.ListRunners()
	s.render(w, r, "runners.html", map[string]any{
		"Runners": runners,
		"Title":   "Runners",
	})
}

// handleUsers lists users.
func (s *Server) handleUsers(w http.ResponseWriter, r *http.Request) {
	users, _ := s.store.ListUsers()
	s.render(w, r, "users.html", map[string]any{
		"Users": users,
		"Title": "Users",
	})
}

// handleUserDetail shows a user's SSH keys.
func (s *Server) handleUserDetail(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	user, err := s.store.GetUser(name)
	if err != nil {
		http.Error(w, "user not found", http.StatusNotFound)
		return
	}
	s.render(w, r, "user_detail.html", map[string]any{
		"User":  user,
		"Title": "User " + user.Name,
	})
}

// handleCreateUser creates a new user.
func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		http.Error(w, "name required", http.StatusBadRequest)
		return
	}
	user := &store.User{
		Name:      name,
		CreatedAt: time.Now(),
	}
	if err := s.store.SaveUser(user); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/users/"+name, http.StatusSeeOther)
}

// handleAddKey adds an SSH key to a user.
func (s *Server) handleAddKey(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	keyName := r.FormValue("key_name")
	pubKey := r.FormValue("public_key")

	user, err := s.store.GetUser(name)
	if err != nil {
		http.Error(w, "user not found", http.StatusNotFound)
		return
	}

	// Simple key addition without fingerprint validation (for now)
	user.SSHKeys = append(user.SSHKeys, store.SSHKey{
		Name:      keyName,
		PublicKey: strings.TrimSpace(pubKey),
		AddedAt:   time.Now(),
	})
	if err := s.store.SaveUser(user); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/users/"+name, http.StatusSeeOther)
}

// handleDeleteKey removes an SSH key.
func (s *Server) handleDeleteKey(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	fingerprint := r.PathValue("fingerprint")

	user, err := s.store.GetUser(name)
	if err != nil {
		http.Error(w, "user not found", http.StatusNotFound)
		return
	}

	keys := make([]store.SSHKey, 0)
	for _, k := range user.SSHKeys {
		if k.Fingerprint != fingerprint {
			keys = append(keys, k)
		}
	}
	user.SSHKeys = keys
	_ = s.store.SaveUser(user)

	w.WriteHeader(http.StatusOK)
}

// handleDeleteUser removes a user.
func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	_ = s.store.DeleteUser(name)
	w.WriteHeader(http.StatusOK)
}

// render clones the base template, parses the requested page template on top,
// and executes it. This ensures each page gets its own "content" block definition.
func (s *Server) render(w http.ResponseWriter, r *http.Request, name string, data map[string]any) {
	data["CSRFToken"] = csrfTokenFromContext(r.Context())
	tmpl, err := s.base.Clone()
	if err != nil {
		log.WithError(err).WithField("template", name).Error("clone base template")
		http.Error(w, "render error", http.StatusInternalServerError)
		return
	}
	tmpl, err = tmpl.ParseFS(s.templateFS, "templates/"+name)
	if err != nil {
		log.WithError(err).WithField("template", name).Error("parse page template")
		http.Error(w, "render error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := tmpl.ExecuteTemplate(w, name, data); err != nil {
		log.WithError(err).WithField("template", name).Error("render error")
		http.Error(w, "render error", http.StatusInternalServerError)
	}
}

func timeAgo(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return t.Format("Jan 2 15:04")
	}
}
