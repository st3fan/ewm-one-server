package sshd

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"os"

	"golang.org/x/crypto/ssh"
)

// LoadOrGenerateHostKey returns the server's persistent host key,
// creating an ed25519 key on first run.
//
// Persistence is the whole point: a key regenerated on restart gives
// every returning visitor a host-key-changed warning and a known_hosts
// edit, which is indistinguishable from an actual attack.
func LoadOrGenerateHostKey(path string) (ssh.Signer, error) {
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := checkHostKeyPerms(path); err != nil {
			return nil, err
		}
		signer, err := ssh.ParsePrivateKey(data)
		if err != nil {
			return nil, fmt.Errorf("parsing host key %s: %w", path, err)
		}
		return signer, nil
	case os.IsNotExist(err):
		return generateHostKey(path)
	default:
		return nil, fmt.Errorf("reading host key %s: %w", path, err)
	}
}

// checkHostKeyPerms refuses a host key any other local user can read.
func checkHostKeyPerms(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat host key %s: %w", path, err)
	}
	if mode := info.Mode().Perm(); mode&0o077 != 0 {
		return fmt.Errorf("host key %s is group/world accessible (mode %#o): chmod 600 it", path, mode)
	}
	return nil
}

func generateHostKey(path string) (ssh.Signer, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generating host key: %w", err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		return nil, fmt.Errorf("marshaling host key: %w", err)
	}
	// 0600 from the moment it exists — never write it readable and fix
	// it afterwards.
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		return nil, fmt.Errorf("writing host key %s: %w", path, err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return nil, fmt.Errorf("building host key signer: %w", err)
	}
	return signer, nil
}
