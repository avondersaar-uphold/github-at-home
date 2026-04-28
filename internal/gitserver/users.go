package gitserver

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"github.com/nektos/github-at-home/internal/store"
	"golang.org/x/crypto/ssh"
)

// AddSSHKey adds an SSH public key to a user, computing its fingerprint.
func AddSSHKey(st store.Backend, username, keyName, pubKeyStr string) error {
	pubKeyStr = strings.TrimSpace(pubKeyStr)
	if pubKeyStr == "" {
		return fmt.Errorf("empty public key")
	}

	// Parse the key to validate it and compute fingerprint
	pubKey, _, _, _, err := ssh.ParseAuthorizedKey([]byte(pubKeyStr))
	if err != nil {
		return fmt.Errorf("invalid SSH public key: %w", err)
	}

	fingerprint := sshFingerprint(pubKey)

	user, err := st.GetUser(username)
	if err != nil {
		return fmt.Errorf("user not found: %w", err)
	}

	// Check for duplicate fingerprint
	for _, k := range user.SSHKeys {
		if k.Fingerprint == fingerprint {
			return fmt.Errorf("key with fingerprint %s already exists", fingerprint)
		}
	}

	user.SSHKeys = append(user.SSHKeys, store.SSHKey{
		Name:        keyName,
		PublicKey:   pubKeyStr,
		Fingerprint: fingerprint,
		AddedAt:     time.Now(),
	})

	return st.SaveUser(user)
}

// RemoveSSHKey removes an SSH key by fingerprint.
func RemoveSSHKey(st store.Backend, username, fingerprint string) error {
	user, err := st.GetUser(username)
	if err != nil {
		return fmt.Errorf("user not found: %w", err)
	}

	found := false
	keys := make([]store.SSHKey, 0, len(user.SSHKeys))
	for _, k := range user.SSHKeys {
		if k.Fingerprint == fingerprint {
			found = true
			continue
		}
		keys = append(keys, k)
	}

	if !found {
		return fmt.Errorf("key not found: %s", fingerprint)
	}

	user.SSHKeys = keys
	return st.SaveUser(user)
}

// LookupSSHKey finds which user owns a given SSH public key.
func LookupSSHKey(st store.Backend, sessionKey ssh.PublicKey) (string, bool) {
	users, err := st.ListUsers()
	if err != nil {
		return "", false
	}

	sessionFP := sshFingerprint(sessionKey)

	for _, user := range users {
		for _, key := range user.SSHKeys {
			if key.Fingerprint == sessionFP {
				return user.Name, true
			}
		}
	}

	return "", false
}

// sshFingerprint computes a SHA256 fingerprint of an SSH public key.
func sshFingerprint(key ssh.PublicKey) string {
	hash := sha256.Sum256(key.Marshal())
	return "SHA256:" + base64.StdEncoding.EncodeToString(hash[:])
}
