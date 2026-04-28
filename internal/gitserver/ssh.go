package gitserver

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/nektos/github-at-home/internal/store"
	log "github.com/sirupsen/logrus"
	gossh "golang.org/x/crypto/ssh"

	glssh "github.com/gliderlabs/ssh"
)

// SSHServer handles git operations over SSH.
type SSHServer struct {
	reposDir    string
	store       store.Backend
	pushHandler PushHandler
	server      *glssh.Server
}

// NewSSHServer creates a new SSH git server.
func NewSSHServer(reposDir string, st store.Backend, handler PushHandler) *SSHServer {
	return &SSHServer{
		reposDir:    reposDir,
		store:       st,
		pushHandler: handler,
	}
}

// ListenAndServe starts the SSH server.
func (s *SSHServer) ListenAndServe(addr string) error {
	s.server = &glssh.Server{
		Addr:             addr,
		Handler:          s.handleSession,
		PublicKeyHandler: s.authPublicKey,
	}

	log.WithField("addr", addr).Info("git SSH server starting")
	return s.server.ListenAndServe()
}

// Close shuts down the SSH server.
func (s *SSHServer) Close() error {
	if s.server != nil {
		return s.server.Close()
	}
	return nil
}

// handleSession handles an SSH session (git-receive-pack or git-upload-pack).
func (s *SSHServer) handleSession(session glssh.Session) {
	rawCmd := session.RawCommand()
	if rawCmd == "" {
		fmt.Fprintln(session.Stderr(), "interactive sessions not supported")
		session.Exit(1)
		return
	}

	parts := strings.SplitN(rawCmd, " ", 2)
	if len(parts) != 2 {
		fmt.Fprintf(session.Stderr(), "invalid command: %s\n", rawCmd)
		session.Exit(1)
		return
	}

	gitCmd := parts[0]
	repoArg := strings.Trim(parts[1], "'\"")
	repoArg = strings.TrimPrefix(repoArg, "/")
	repoName := strings.TrimSuffix(repoArg, ".git")

	if gitCmd != "git-receive-pack" && gitCmd != "git-upload-pack" {
		fmt.Fprintf(session.Stderr(), "unknown command: %s\n", gitCmd)
		session.Exit(1)
		return
	}

	repoPath := filepath.Join(s.reposDir, repoName+".git")

	// Auto-create on push
	if gitCmd == "git-receive-pack" {
		if _, err := os.Stat(repoPath); os.IsNotExist(err) {
			if err := s.ensureRepo(repoName, repoPath); err != nil {
				fmt.Fprintf(session.Stderr(), "failed to create repo: %v\n", err)
				session.Exit(1)
				return
			}
		}
	} else {
		// For fetch/clone, repo must exist
		if _, err := os.Stat(repoPath); os.IsNotExist(err) {
			fmt.Fprintf(session.Stderr(), "repository not found: %s\n", repoName)
			session.Exit(1)
			return
		}
	}

	// Run the git command
	cmd := exec.Command(gitCmd, repoPath)
	cmd.Stdin = session
	cmd.Stdout = session
	cmd.Stderr = session.Stderr()

	if err := cmd.Run(); err != nil {
		log.WithError(err).WithField("cmd", gitCmd).Warn("git command failed")
		session.Exit(1)
		return
	}

	// After successful receive-pack, detect what was pushed
	if gitCmd == "git-receive-pack" {
		s.detectPushes(repoName)
	}

	session.Exit(0)
}

// detectPushes reads the latest refs to determine what was pushed.
// For SSH, we don't have the post-receive hook data directly, so we use a
// simple approach: the push handler just needs the repo name.
// In a more complete implementation, we'd capture the pre/post receive data.
func (s *SSHServer) detectPushes(repoName string) {
	if s.pushHandler == nil {
		return
	}

	repoPath := filepath.Join(s.reposDir, repoName+".git")

	// Read HEAD to get the latest SHA
	cmd := exec.Command("git", "-C", repoPath, "rev-parse", "HEAD")
	out, err := cmd.Output()
	if err != nil {
		log.WithError(err).Warn("failed to get HEAD after push")
		return
	}
	sha := strings.TrimSpace(string(out))

	// Read symbolic ref for HEAD
	cmd = exec.Command("git", "-C", repoPath, "symbolic-ref", "HEAD")
	refOut, err := cmd.Output()
	ref := "refs/heads/main"
	if err == nil {
		ref = strings.TrimSpace(string(refOut))
	}

	pushes := []PushInfo{{
		OldSHA:   "0000000000000000000000000000000000000000",
		NewSHA:   sha,
		Ref:      ref,
		RepoName: repoName,
	}}

	go s.pushHandler(repoName, pushes)
}

// authPublicKey authenticates SSH sessions using stored public keys.
func (s *SSHServer) authPublicKey(ctx glssh.Context, key glssh.PublicKey) bool {
	if s.store == nil {
		return false
	}

	// Convert glssh.PublicKey to crypto/ssh.PublicKey for fingerprinting
	cryptoKey, err := gossh.ParsePublicKey(key.Marshal())
	if err != nil {
		return false
	}

	username, found := LookupSSHKey(s.store, cryptoKey)
	if found {
		log.WithFields(log.Fields{
			"user":   username,
			"remote": ctx.RemoteAddr(),
		}).Debug("SSH key authenticated")
		return true
	}

	return false
}

// ensureRepo creates a bare repo (same as HTTP server).
func (s *SSHServer) ensureRepo(repoName, repoPath string) error {
	cmd := exec.Command("git", "init", "--bare", repoPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git init --bare: %s: %w", out, err)
	}

	if s.store != nil {
		_ = s.store.SaveRepo(&store.RepoRecord{
			Name:          repoName,
			DefaultBranch: "main",
			TriggerAuto:   true,
		})
	}

	log.WithField("repo", repoName).Info("created bare repo via SSH")
	return nil
}

// Ensure we import io (used indirectly)
var _ = io.Discard
