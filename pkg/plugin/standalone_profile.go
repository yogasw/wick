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
	FullAccess        bool     `json:"full_access,omitempty"`
	BlockedOperations []string `json:"blocked_operations,omitempty"`
	RedirectWhitelist []string `json:"oauth_redirect_whitelist,omitempty"`
	ExtraRedirect     string   `json:"oauth_allow_redirect,omitempty"`
	Auth              string   `json:"auth,omitempty"`
	Path              string   `json:"path,omitempty"`
	Header            string   `json:"header,omitempty"`
	BearerToken       string   `json:"mcp_bearer_token"`
	Port              int      `json:"port"`
	BaseURL           string   `json:"base_url"`
	PublicURL         string   `json:"public_url,omitempty"`
	ClientID          string   `json:"oauth_client_id,omitempty"`
	ClientSecret      string   `json:"oauth_client_secret,omitempty"`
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
		p = standaloneProfile{Path: opts.route, BearerToken: rand.Text(), Port: 8765, BaseURL: opts.oauth.publicURL, ClientID: opts.oauth.clientID, ClientSecret: ""}
		if !opts.quick && p.ClientID == "" {
			p.ClientID = "chatgpt-local"
			p.ClientSecret = rand.Text() + rand.Text()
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

func writeMCPProfileFile(path string, value any) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".mcp-profile-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	enc := json.NewEncoder(tmp)
	enc.SetIndent("", "  ")
	err = enc.Encode(value)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func prepareMCPProfile(path string, opts mcpOptions, profile standaloneProfile) (standaloneProfile, string, error) {
	if opts.oauth.publicURL != "" {
		profile.BaseURL, profile.PublicURL = opts.oauth.publicURL, ""
	}
	if len(opts.oauth.redirectWhitelist) > 0 {
		profile.RedirectWhitelist = opts.oauth.redirectWhitelist
	}
	if opts.oauth.extraRedirect != "" {
		profile.ExtraRedirect = opts.oauth.extraRedirect
	}
	if opts.oauthOnly {
		profile.Auth = "oauth"
	}
	keyPath := path + ".oauth-key.json"
	var key mcpOAuthKey
	data, err := os.ReadFile(keyPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		key.Secret = profile.ClientSecret
		if key.Secret == "" {
			key.Secret = rand.Text() + rand.Text()
		}
		if err := writeMCPProfileFile(keyPath, key); err != nil {
			return profile, "", err
		}
	case err != nil:
		return profile, "", err
	default:
		if json.Unmarshal(data, &key) != nil || len(key.Secret) < 32 {
			return profile, "", fmt.Errorf("invalid local OAuth key file %s", keyPath)
		}
	}
	// Preserve a legacy secret as an explicit override if it differs from
	// an already migrated key. New profiles expose no client credentials.
	if key.Secret == profile.ClientSecret {
		profile.ClientSecret = ""
	}
	if profile.ClientID == "chatgpt-local" {
		profile.ClientID = ""
	}
	return profile, key.Secret, nil
}

type mcpOAuthKey struct {
	Secret string `json:"secret"`
}
