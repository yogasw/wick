package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"unicode/utf8"
)

const apiURL = "https://api.github.com"

type apiError int

func (e apiError) Error() string { return fmt.Sprintf("GitHub API returned HTTP %d", e) }

func (v vault) request(ctx context.Context, method, endpoint string, body, out any, limit int64) error {
	var payload io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, v.base+endpoint, payload)
	if err != nil {
		return errors.New("cannot construct GitHub request")
	}
	req.Header.Set("Authorization", "Bearer "+v.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := v.http.Do(req)
	if err != nil {
		return fmt.Errorf("GitHub request failed: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return apiError(res.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return err
	}
	if int64(len(raw)) > limit {
		return errors.New("GitHub response exceeds connector size limit")
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return errors.New("invalid GitHub API response")
	}
	return nil
}

func (v vault) resolveBranch(ctx context.Context) (string, error) {
	if v.branch != "" {
		return v.branch, nil
	}
	var repo struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := v.request(ctx, http.MethodGet, "", nil, &repo, 128<<10); err != nil {
		return "", err
	}
	if repo.DefaultBranch == "" {
		return "", errors.New("GitHub repository has no default branch")
	}
	return repo.DefaultBranch, nil
}

type treeEntry struct {
	Path string `json:"path"`
	Type string `json:"type"`
	Mode string `json:"mode"`
	SHA  string `json:"sha"`
	Size int    `json:"size"`
}

func (e treeEntry) isMarkdown() bool {
	return e.Type == "blob" && (e.Mode == "100644" || e.Mode == "100755") &&
		strings.EqualFold(path.Ext(e.Path), ".md")
}

func (v vault) tree(ctx context.Context, branch string) ([]treeEntry, error) {
	var out struct {
		Tree      []treeEntry `json:"tree"`
		Truncated bool        `json:"truncated"`
	}
	endpoint := "/git/trees/" + url.PathEscape(branch) + "?recursive=1"
	if err := v.request(ctx, http.MethodGet, endpoint, nil, &out, 8<<20); err != nil {
		return nil, err
	}
	if out.Truncated {
		return nil, errors.New("GitHub truncated the repository tree")
	}
	return out.Tree, nil
}

func (v vault) blob(ctx context.Context, entry treeEntry) (string, error) {
	if entry.Size > maxNoteBytes {
		return "", errors.New("note exceeds 256 KiB")
	}
	var out struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	endpoint := "/git/blobs/" + url.PathEscape(entry.SHA)
	if err := v.request(ctx, http.MethodGet, endpoint, nil, &out, 512<<10); err != nil {
		return "", err
	}
	if out.Encoding != "base64" {
		return "", errors.New("unsupported GitHub blob encoding")
	}
	raw, err := base64.StdEncoding.DecodeString(out.Content)
	if err != nil || !utf8.Valid(raw) {
		return "", errors.New("note is not valid UTF-8")
	}
	if len(raw) > maxNoteBytes {
		return "", errors.New("note exceeds 256 KiB")
	}
	return string(raw), nil
}

type writeRequest struct {
	Message string `json:"message"`
	Content string `json:"content"`
	Branch  string `json:"branch"`
	SHA     string `json:"sha,omitempty"`
}

func (v vault) write(ctx context.Context, name string, req writeRequest) (string, error) {
	var out struct {
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	segments := strings.Split(name, "/")
	for i := range segments {
		segments[i] = url.PathEscape(segments[i])
	}
	err := v.request(ctx, http.MethodPut, "/contents/"+strings.Join(segments, "/"), req, &out, 3<<20)
	if errors.Is(err, apiError(http.StatusConflict)) {
		return "", errors.New("daily note changed while writing, reload it before retrying")
	}
	return out.Commit.SHA, err
}
