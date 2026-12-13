package main

import (
	"context"
	"encoding/base64"
	"errors"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	maxNoteBytes   = 256 << 10
	maxAppendBytes = 32 << 10
	searchPageSize = 12
)

var repositoryPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_.-]+$`)

type vault struct {
	http        *http.Client
	base        string
	token       string
	branch      string
	root        string
	dailyFolder string
	dailyFormat string
	location    *time.Location
}

func newVault(client *http.Client, cfg Config) (vault, error) {
	repo := strings.TrimSpace(cfg.Repository)
	if !repositoryPattern.MatchString(repo) || strings.HasSuffix(repo, "/.") || strings.HasSuffix(repo, "/..") {
		return vault{}, errors.New("repository must use GitHub owner/repo format")
	}
	token := strings.TrimSpace(cfg.Token)
	if token == "" {
		return vault{}, errors.New("GitHub token is required")
	}
	for _, folder := range []string{cfg.VaultFolder, cfg.DailyFolder} {
		if folder != "" && !validNotePath(folder) {
			return vault{}, errors.New("vault and daily folders must be visible, relative paths")
		}
	}
	zone := cfg.Timezone
	if zone == "" {
		zone = "UTC"
	}
	location, err := time.LoadLocation(zone)
	if err != nil {
		return vault{}, errors.New("invalid IANA timezone")
	}
	format := cfg.DailyFormat
	if format == "" {
		format = "2006-01-02"
	}
	httpClient := *client
	// Repository redirects could change which vault receives a write.
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return vault{
		http: &httpClient, base: apiURL + "/repos/" + repo, token: token,
		branch: strings.TrimSpace(cfg.Branch), root: cfg.VaultFolder, dailyFolder: cfg.DailyFolder,
		dailyFormat: format, location: location,
	}, nil
}

func validNotePath(name string) bool {
	if !fs.ValidPath(name) || strings.ContainsAny(name, "\\\x00\r\n") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if strings.HasPrefix(part, ".") {
			return false
		}
	}
	return true
}

type dailyNote struct {
	Path    string `json:"path"`
	Branch  string `json:"branch"`
	Exists  bool   `json:"exists"`
	Content string `json:"content"`
}

func (v vault) dailyPath(now time.Time) (string, error) {
	name := now.In(v.location).Format(v.dailyFormat) + ".md"
	if !validNotePath(name) {
		return "", errors.New("daily format produced an invalid note path")
	}
	return path.Join(v.dailyFolder, name), nil
}

func (v vault) loadDaily(ctx context.Context, now time.Time) (dailyNote, string, error) {
	name, err := v.dailyPath(now)
	if err != nil {
		return dailyNote{}, "", err
	}
	branch, err := v.resolveBranch(ctx)
	if err != nil {
		return dailyNote{}, "", err
	}
	note := dailyNote{Path: name, Branch: branch}
	entries, err := v.tree(ctx, branch)
	if err != nil {
		return dailyNote{}, "", err
	}
	repoPath := path.Join(v.root, note.Path)
	for _, entry := range entries {
		if entry.Path != repoPath {
			continue
		}
		if !entry.isMarkdown() {
			return dailyNote{}, "", errors.New("daily path is not a regular Markdown file")
		}
		note.Exists = true
		note.Content, err = v.blob(ctx, entry)
		return note, entry.SHA, err
	}
	return note, "", nil
}

func (v vault) daily(ctx context.Context, now time.Time) (dailyNote, error) {
	note, _, err := v.loadDaily(ctx, now)
	return note, err
}

type appendResult struct {
	Path    string `json:"path"`
	Branch  string `json:"branch"`
	Commit  string `json:"commit"`
	Created bool   `json:"created"`
}

func (v vault) append(ctx context.Context, now time.Time, content string) (appendResult, error) {
	content = strings.TrimRight(content, "\r\n")
	if strings.TrimSpace(content) == "" {
		return appendResult{}, errors.New("append content is required")
	}
	note, sha, err := v.loadDaily(ctx, now)
	if err != nil {
		return appendResult{}, err
	}
	newline := "\n"
	if strings.Contains(note.Content, "\r\n") {
		newline = "\r\n"
	}
	existing := note.Content
	if existing != "" && !strings.HasSuffix(existing, "\n") {
		existing += newline
	}
	content = strings.ReplaceAll(strings.ReplaceAll(content, "\r\n", "\n"), "\n", newline)
	updated := existing + content + newline
	if len(updated) > maxNoteBytes {
		return appendResult{}, errors.New("updated note exceeds 256 KiB")
	}
	commit, err := v.write(ctx, path.Join(v.root, note.Path), writeRequest{
		Message: "Update Obsidian daily note",
		Content: base64.StdEncoding.EncodeToString([]byte(updated)),
		Branch:  note.Branch, SHA: sha,
	})
	if err != nil {
		return appendResult{}, err
	}
	return appendResult{Path: note.Path, Branch: note.Branch, Commit: commit, Created: !note.Exists}, nil
}

type searchMatch struct {
	Path    string `json:"path"`
	Line    int    `json:"line,omitempty"`
	Snippet string `json:"snippet,omitempty"`
}

type searchResult struct {
	Matches      []searchMatch `json:"matches"`
	NextOffset   int           `json:"next_offset,omitempty"`
	SkippedLarge int           `json:"skipped_large,omitempty"`
}

func (v vault) search(ctx context.Context, input string, offset int) (searchResult, error) {
	query := strings.ToLower(strings.TrimSpace(input))
	if query == "" || len(query) > 256 || offset < 0 {
		return searchResult{}, errors.New("provide a query of 1–256 bytes and a nonnegative offset")
	}
	branch, err := v.resolveBranch(ctx)
	if err != nil {
		return searchResult{}, err
	}
	entries, err := v.tree(ctx, branch)
	if err != nil {
		return searchResult{}, err
	}
	prefix := ""
	if v.root != "" {
		prefix = v.root + "/"
	}
	files := entries[:0]
	for _, entry := range entries {
		relative, inside := strings.CutPrefix(entry.Path, prefix)
		if inside && entry.isMarkdown() && validNotePath(relative) {
			files = append(files, entry)
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	result := searchResult{Matches: []searchMatch{}}
	if offset >= len(files) {
		return result, nil
	}
	end := min(offset+searchPageSize, len(files))
	for _, entry := range files[offset:end] {
		name := strings.TrimPrefix(entry.Path, prefix)
		if strings.Contains(strings.ToLower(name), query) {
			result.Matches = append(result.Matches, searchMatch{Path: name})
			continue
		}
		if entry.Size > maxNoteBytes {
			result.SkippedLarge++
			continue
		}
		content, err := v.blob(ctx, entry)
		if err != nil {
			return searchResult{}, err
		}
		if match, ok := findLine(name, content, query); ok {
			result.Matches = append(result.Matches, match)
		}
	}
	if end < len(files) {
		result.NextOffset = end
	}
	return result, nil
}

func findLine(name, content, query string) (searchMatch, bool) {
	for index, line := range strings.Split(content, "\n") {
		lower := strings.ToLower(line)
		offset := strings.Index(lower, query)
		if offset < 0 {
			continue
		}
		// Byte widths can change during case folding. Use a rune index for snippets.
		start := max(0, len([]rune(lower[:offset]))-45)
		chars := []rune(strings.TrimRight(line, "\r"))
		start = min(start, len(chars))
		end := min(len(chars), start+300)
		return searchMatch{Path: name, Line: index + 1, Snippet: string(chars[start:end])}, true
	}
	return searchMatch{}, false
}
