package gitserver

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
)

// PushEvent represents a GitHub-compatible push event payload.
type PushEvent struct {
	Ref        string       `json:"ref"`
	Before     string       `json:"before"`
	After      string       `json:"after"`
	Created    bool         `json:"created"`
	Deleted    bool         `json:"deleted"`
	Forced     bool         `json:"forced"`
	HeadCommit *CommitInfo  `json:"head_commit,omitempty"`
	Repository *RepoInfo    `json:"repository"`
	Pusher     *PusherInfo  `json:"pusher"`
}

// CommitInfo holds commit metadata in the event JSON.
type CommitInfo struct {
	ID        string    `json:"id"`
	Message   string    `json:"message"`
	Timestamp time.Time `json:"timestamp"`
	Author    *Author   `json:"author"`
}

// Author holds author info.
type Author struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// RepoInfo holds repository metadata for event JSON.
type RepoInfo struct {
	Name          string `json:"name"`
	FullName      string `json:"full_name"`
	CloneURL      string `json:"clone_url"`
	DefaultBranch string `json:"default_branch"`
}

// PusherInfo holds pusher metadata.
type PusherInfo struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// GeneratePushEvent creates a GitHub-compatible push event JSON for a bare repo push.
func GeneratePushEvent(bareRepoPath, repoName, oldSHA, newSHA, ref, cloneURL, defaultBranch string) ([]byte, error) {
	event := &PushEvent{
		Ref:     ref,
		Before:  oldSHA,
		After:   newSHA,
		Created: oldSHA == "0000000000000000000000000000000000000000",
		Deleted: newSHA == "0000000000000000000000000000000000000000",
		Repository: &RepoInfo{
			Name:          repoName,
			FullName:      repoName,
			CloneURL:      cloneURL,
			DefaultBranch: defaultBranch,
		},
		Pusher: &PusherInfo{
			Name: currentUser(),
		},
	}

	// Try to get head commit info
	if !event.Deleted {
		repo, err := git.PlainOpen(bareRepoPath)
		if err == nil {
			hash := plumbing.NewHash(newSHA)
			commit, err := repo.CommitObject(hash)
			if err == nil {
				event.HeadCommit = &CommitInfo{
					ID:        commit.Hash.String(),
					Message:   commit.Message,
					Timestamp: commit.Author.When,
					Author: &Author{
						Name:  commit.Author.Name,
						Email: commit.Author.Email,
					},
				}
			}
		}
	}

	return json.Marshal(event)
}

// GenerateCreateEvent creates a GitHub-compatible create event JSON.
func GenerateCreateEvent(repoName, refName, refType, cloneURL, defaultBranch string) ([]byte, error) {
	event := map[string]any{
		"ref":      refName,
		"ref_type": refType,
		"repository": map[string]string{
			"name":           repoName,
			"full_name":      repoName,
			"clone_url":      cloneURL,
			"default_branch": defaultBranch,
		},
		"sender": map[string]string{
			"login": currentUser(),
		},
	}

	return json.Marshal(event)
}

func currentUser() string {
	if u := os.Getenv("USER"); u != "" {
		return u
	}
	return "unknown"
}

// PushInfo holds parsed post-receive hook data.
type PushInfo struct {
	OldSHA   string
	NewSHA   string
	Ref      string
	RepoName string
}

// ParsePostReceive parses the stdin line from a post-receive hook.
func ParsePostReceive(line string) (*PushInfo, error) {
	var old, new_, ref string
	if _, err := fmt.Sscanf(line, "%s %s %s", &old, &new_, &ref); err != nil {
		return nil, fmt.Errorf("parse post-receive line: %w", err)
	}
	return &PushInfo{
		OldSHA: old,
		NewSHA: new_,
		Ref:    ref,
	}, nil
}
