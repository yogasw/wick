package plugin

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// standaloneProfile holds restart defaults and the private client credential.
// The OAuth secret and bearer credential can be rotated independently.
type standaloneProfile struct {
	BearerToken  string `json:"mcp_bearer_token"`
	Port         int    `json:"port"`
	PublicURL    string `json:"public_url"`
	ClientID     string `json:"oauth_client_id"`
	ClientSecret string `json:"oauth_client_secret"`
}

func loadStandaloneProfile(key string, opts mcpOptions) (standaloneProfile, string, error) {
	var p standaloneProfile
	if err := ValidateKey(key); err != nil {
		return p, "", err
	}
	root, err := os.UserConfigDir()
	if err != nil {
		return p, "", err
	}
	dir := filepath.Join(root, "wick", "mcp")
	path := filepath.Join(dir, key+".json")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		p = standaloneProfile{BearerToken: rand.Text(), Port: opts.port, PublicURL: opts.oauth.publicURL, ClientID: opts.oauth.clientID, ClientSecret: rand.Text() + rand.Text()}
		if p.Port == 0 {
			p.Port = 8765
		}
		if p.ClientID == "" {
			p.ClientID = "chatgpt-local"
		}
		if err := os.MkdirAll(dir, 0700); err != nil {
			return p, path, err
		}
		f, err := os.CreateTemp(dir, ".profile-*")
		if err != nil {
			return p, path, err
		}
		defer os.Remove(f.Name())
		err = json.NewEncoder(f).Encode(p)
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return p, path, err
		}
		if err = os.Link(f.Name(), path); err == nil {
			return p, path, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return p, path, err
		}
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return p, path, err
	}
	p = standaloneProfile{}
	if err := json.Unmarshal(data, &p); err != nil {
		return p, path, fmt.Errorf("read %s: %w", path, err)
	}
	return p, path, nil
}
