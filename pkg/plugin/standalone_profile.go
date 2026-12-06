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
	Auth         string `json:"auth,omitempty"`
	Path         string `json:"path,omitempty"`
	Header       string `json:"header,omitempty"`
	BearerToken  string `json:"mcp_bearer_token"`
	Port         int    `json:"port"`
	BaseURL      string `json:"base_url"`
	PublicURL    string `json:"public_url,omitempty"`
	ClientID     string `json:"oauth_client_id"`
	ClientSecret string `json:"oauth_client_secret"`
}

func loadStandaloneProfile(key string, opts mcpOptions) (standaloneProfile, string, error) {
	var p standaloneProfile
	if err := ValidateKey(key); err != nil {
		return p, "", err
	}
	path := opts.profilePath
	if path == "" {
		root, err := os.UserConfigDir()
		if err != nil {
			return p, "", err
		}
		path = filepath.Join(root, "wick", "mcp", key+".json")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return p, "", err
	}
	dir := filepath.Dir(path)
	p, err = readStandaloneProfile(path)
	if errors.Is(err, os.ErrNotExist) {
		p = standaloneProfile{Path: opts.route, BearerToken: rand.Text(), Port: 8765, BaseURL: opts.oauth.publicURL, ClientID: opts.oauth.clientID, ClientSecret: rand.Text() + rand.Text()}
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
		encoder := json.NewEncoder(f)
		encoder.SetIndent("", "  ")
		err = encoder.Encode(p)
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
		p, err = readStandaloneProfile(path)
	}
	if err != nil {
		return p, path, err
	}
	return p, path, nil
}

func readStandaloneProfile(path string) (standaloneProfile, error) {
	var p standaloneProfile
	data, err := os.ReadFile(path)
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return p, fmt.Errorf("invalid MCP config JSON (%s)", path)
	}
	return p, nil
}
