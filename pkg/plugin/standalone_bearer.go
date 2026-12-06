package plugin

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

type standaloneBearerOptions struct {
	token string
	path  string
}

type standaloneBearerConfig struct {
	Token string `json:"mcp_bearer_token"`
}

func standaloneBearerToken(key string, opts standaloneBearerOptions, envToken string) (string, string, error) {
	token := opts.token
	if token == "" {
		token = envToken
	}
	if token != "" {
		return token, "", validateBearerToken(token)
	}

	path := opts.path
	if path == "" {
		if err := ValidateKey(key); err != nil {
			return "", "", err
		}
		root, err := os.UserConfigDir()
		if err != nil {
			return "", "", fmt.Errorf("locate MCP token config: %w", err)
		}
		path = filepath.Join(root, "wick", "mcp-tokens", key+".json")
	}
	token, err := readStandaloneBearerToken(path)
	if errors.Is(err, os.ErrNotExist) {
		token, err = createStandaloneBearerToken(path)
	}
	if err != nil {
		return "", "", fmt.Errorf("load MCP bearer token from %s: %w", path, err)
	}
	return token, path, nil
}

func validateBearerToken(token string) error {
	if token == "" || strings.IndexFunc(token, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return errors.New("MCP bearer token must be nonempty and contain no whitespace or control characters")
	}
	return nil
}

func readStandaloneBearerToken(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() > 4096 {
		return "", errors.New("invalid MCP token config file")
	}
	raw, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil {
		return "", err
	}
	var config standaloneBearerConfig
	if err := json.Unmarshal(raw, &config); err != nil {
		return "", err
	}
	return config.Token, validateBearerToken(config.Token)
}

func createStandaloneBearerToken(path string) (string, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	temp, err := os.CreateTemp(dir, ".mcp-token-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(temp.Name())
	token := rand.Text()
	err = json.NewEncoder(temp).Encode(standaloneBearerConfig{Token: token})
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	// Publish the completed file without replacing a token that another
	// process may have created while this process was starting.
	if err := os.Link(temp.Name(), path); errors.Is(err, os.ErrExist) {
		return readStandaloneBearerToken(path)
	} else if err != nil {
		return "", err
	}
	return token, nil
}
