package main

import (
	"context"
	"encoding/base64"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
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

type noteListResult struct {
	Branch     string   `json:"branch"`
	Notes      []string `json:"notes"`
	Folders    []string `json:"folders"`
	NextOffset int      `json:"next_offset,omitempty"`
}

func (v vault) list(ctx context.Context, folder string, offset int) (noteListResult, error) {
	if offset < 0 || (folder != "" && !validNotePath(folder)) {
		return noteListResult{}, errors.New("invalid folder or offset")
	}
	branch, err := v.resolveBranch(ctx)
	if err != nil {
		return noteListResult{}, err
	}
	entries, err := v.tree(ctx, branch)
	if err != nil {
		return noteListResult{}, err
	}
	prefix := path.Join(v.root, folder)
	if prefix == "." {
		prefix = ""
	}
	if prefix != "" {
		prefix += "/"
	}
	all := make([]string, 0)
	folders := map[string]struct{}{}
	for _, entry := range entries {
		relative, ok := strings.CutPrefix(entry.Path, path.Join(v.root)+"/")
		if v.root == "" {
			relative, ok = entry.Path, true
		}
		if !ok {
			continue
		}
		keepFile := path.Base(relative) == ".keep" && validNotePath(path.Dir(relative))
		if !validNotePath(relative) && !keepFile {
			continue
		}
		parts := strings.Split(relative, "/")
		for i := 1; i < len(parts); i++ {
			folders[strings.Join(parts[:i], "/")] = struct{}{}
		}
		if entry.isMarkdown() && (folder == "" || strings.HasPrefix(relative, folder+"/")) {
			all = append(all, relative)
		}
	}
	sort.Strings(all)
	result := noteListResult{Branch: branch, Notes: []string{}, Folders: []string{}}
	for f := range folders {
		if folder == "" || strings.HasPrefix(f, folder+"/") {
			result.Folders = append(result.Folders, f)
		}
	}
	sort.Strings(result.Folders)
	if offset >= len(all) {
		return result, nil
	}
	end := min(offset+100, len(all))
	result.Notes = all[offset:end]
	if end < len(all) {
		result.NextOffset = end
	}
	return result, nil
}

func (v vault) read(ctx context.Context, name string) (dailyNote, error) {
	entry, branch, err := v.findNote(ctx, name)
	if err != nil {
		return dailyNote{}, err
	}
	content, err := v.blob(ctx, entry)
	return dailyNote{Path: name, Branch: branch, Exists: true, Content: content}, err
}

func (v vault) findNote(ctx context.Context, name string) (treeEntry, string, error) {
	if !validNotePath(name) || !strings.EqualFold(path.Ext(name), ".md") {
		return treeEntry{}, "", errors.New("note path must be a visible Markdown file")
	}
	branch, err := v.resolveBranch(ctx)
	if err != nil {
		return treeEntry{}, "", err
	}
	entries, err := v.tree(ctx, branch)
	if err != nil {
		return treeEntry{}, "", err
	}
	full := path.Join(v.root, name)
	for _, e := range entries {
		if e.Path == full && e.isMarkdown() {
			return e, branch, nil
		}
	}
	return treeEntry{}, "", apiError(http.StatusNotFound)
}

func (v vault) create(ctx context.Context, name, content string) (appendResult, error) {
	if !validNotePath(name) || !strings.EqualFold(path.Ext(name), ".md") || len(content) > maxNoteBytes {
		return appendResult{}, errors.New("provide a valid Markdown path and content up to 256 KiB")
	}
	branch, err := v.resolveBranch(ctx)
	if err != nil {
		return appendResult{}, err
	}
	entries, err := v.tree(ctx, branch)
	if err != nil {
		return appendResult{}, err
	}
	full := path.Join(v.root, name)
	for _, e := range entries {
		if e.Path == full {
			return appendResult{}, errors.New("note already exists")
		}
	}
	sha, err := v.write(ctx, full, writeRequest{Message: "Create Obsidian note", Content: base64.StdEncoding.EncodeToString([]byte(content)), Branch: branch})
	return appendResult{Path: name, Branch: branch, Commit: sha, Created: true}, err
}

func (v vault) update(ctx context.Context, name, content string) (appendResult, error) {
	if len(content) > maxNoteBytes {
		return appendResult{}, errors.New("note exceeds 256 KiB")
	}
	entry, branch, err := v.findNote(ctx, name)
	if err != nil {
		return appendResult{}, err
	}
	sha, err := v.write(ctx, path.Join(v.root, name), writeRequest{Message: "Update Obsidian note", Content: base64.StdEncoding.EncodeToString([]byte(content)), Branch: branch, SHA: entry.SHA})
	return appendResult{Path: name, Branch: branch, Commit: sha}, err
}

func (v vault) move(ctx context.Context, source, destination string) (appendResult, error) {
	note, err := v.read(ctx, source)
	if err != nil {
		return appendResult{}, err
	}
	created, err := v.create(ctx, destination, note.Content)
	if err != nil {
		return appendResult{}, err
	}
	removed, err := v.remove(ctx, source)
	if err != nil {
		return appendResult{}, err
	}
	return appendResult{Path: destination, Branch: removed.Branch, Commit: removed.Commit, Created: created.Created}, nil
}

func (v vault) remove(ctx context.Context, name string) (appendResult, error) {
	entry, branch, err := v.findNote(ctx, name)
	if err != nil {
		return appendResult{}, err
	}
	var result struct {
		Commit struct {
			SHA string `json:"sha"`
		}
	}
	segments := strings.Split(path.Join(v.root, name), "/")
	for i := range segments {
		segments[i] = url.PathEscape(segments[i])
	}
	err = v.request(ctx, http.MethodDelete, "/contents/"+strings.Join(segments, "/"), map[string]string{"message": "Delete Obsidian note", "sha": entry.SHA, "branch": branch}, &result, 1<<20)
	return appendResult{Path: name, Branch: branch, Commit: result.Commit.SHA}, err
}

type tagSummary struct {
	Tag   string `json:"tag"`
	Count int    `json:"count"`
}

type tagListResult struct {
	Tags       []tagSummary `json:"tags"`
	NextOffset int          `json:"next_offset,omitempty"`
}

func (v vault) createFolder(ctx context.Context, folder string) (appendResult, error) {
	if !validNotePath(folder) || strings.HasSuffix(folder, ".md") {
		return appendResult{}, errors.New("provide a visible folder path relative to the vault")
	}
	branch, err := v.resolveBranch(ctx)
	if err != nil {
		return appendResult{}, err
	}
	entries, err := v.tree(ctx, branch)
	if err != nil {
		return appendResult{}, err
	}
	fullFolder := path.Join(v.root, folder)
	prefix := fullFolder + "/"
	for _, entry := range entries {
		if strings.HasPrefix(entry.Path, prefix) {
			return appendResult{}, errors.New("folder already exists")
		}
	}
	keepPath := path.Join(fullFolder, ".keep")
	sha, err := v.write(ctx, keepPath, writeRequest{
		Message: "Create Obsidian folder",
		Content: base64.StdEncoding.EncodeToString(nil),
		Branch:  branch,
	})
	return appendResult{Path: path.Join(folder, ".keep"), Branch: branch, Commit: sha, Created: true}, err
}

func (v vault) tags(ctx context.Context, folder string, offset int) (tagListResult, error) {
	if offset < 0 || (folder != "" && !validNotePath(folder)) {
		return tagListResult{}, errors.New("invalid folder or offset")
	}
	branch, err := v.resolveBranch(ctx)
	if err != nil {
		return tagListResult{}, err
	}
	entries, err := v.tree(ctx, branch)
	if err != nil {
		return tagListResult{}, err
	}
	prefix := ""
	if v.root != "" {
		prefix = v.root + "/"
	}
	counts := make(map[string]int)
	processed := 0
	for _, entry := range entries {
		relative, ok := strings.CutPrefix(entry.Path, prefix)
		if !ok || !entry.isMarkdown() || !validNotePath(relative) ||
			(folder != "" && !strings.HasPrefix(relative, folder+"/")) {
			continue
		}
		if processed < offset {
			processed++
			continue
		}
		if processed >= offset+searchPageSize {
			break
		}
		processed++
		if entry.Size > maxNoteBytes {
			continue
		}
		content, err := v.blob(ctx, entry)
		if err != nil {
			return tagListResult{}, err
		}
		for _, tag := range extractTags(content) {
			counts[tag]++
		}
	}
	result := tagListResult{Tags: make([]tagSummary, 0, len(counts))}
	for tag, count := range counts {
		result.Tags = append(result.Tags, tagSummary{Tag: tag, Count: count})
	}
	sort.Slice(result.Tags, func(i, j int) bool { return result.Tags[i].Tag < result.Tags[j].Tag })
	if processed >= offset+searchPageSize {
		result.NextOffset = processed
	}
	return result, nil
}

var inlineTagPattern = regexp.MustCompile(`(?:^|[[:space:]])#([[:alnum:]_/-]+)`)

func extractTags(content string) []string {
	seen := map[string]struct{}{}
	add := func(tag string) {
		tag = strings.TrimSpace(strings.Trim(tag, `"'[]`))
		tag = strings.TrimPrefix(tag, "#")
		if tag != "" {
			seen[tag] = struct{}{}
		}
	}
	parseInline := func(value string) {
		value = strings.Trim(strings.TrimSpace(value), "[]")
		for _, item := range strings.Split(value, ",") {
			add(item)
		}
	}
	if strings.HasPrefix(content, "---\n") {
		if end := strings.Index(content[4:], "\n---"); end >= 0 {
			lines := strings.Split(content[4:4+end], "\n")
			for i, line := range lines {
				key, value, found := strings.Cut(strings.TrimSpace(line), ":")
				if !found || (key != "tags" && key != "tag") {
					continue
				}
				if strings.TrimSpace(value) != "" {
					parseInline(value)
					continue
				}
				for _, item := range lines[i+1:] {
					trimmed := strings.TrimSpace(item)
					if trimmed == "" || strings.HasPrefix(trimmed, "#") {
						continue
					}
					if value, ok := strings.CutPrefix(trimmed, "- "); ok {
						add(value)
						continue
					}
					if !strings.HasPrefix(item, " ") && !strings.HasPrefix(item, "\t") {
						break
					}
				}
			}
		}
	}
	for _, match := range inlineTagPattern.FindAllStringSubmatch(content, -1) {
		add(match[1])
	}
	out := make([]string, 0, len(seen))
	for tag := range seen {
		out = append(out, tag)
	}
	sort.Strings(out)
	return out
}

func (v vault) uploadImage(ctx context.Context, name, encoded string) (appendResult, error) {
	ext := strings.ToLower(path.Ext(name))
	switch ext {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
	default:
		return appendResult{}, errors.New("image must be PNG, JPEG, GIF, or WebP")
	}
	if !validNotePath(name) || len(encoded) > 12<<20 {
		return appendResult{}, errors.New("invalid image path or encoded size exceeds limit")
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(raw) == 0 || len(raw) > 8<<20 {
		return appendResult{}, errors.New("image data must be valid base64 up to 8 MiB")
	}
	branch, err := v.resolveBranch(ctx)
	if err != nil {
		return appendResult{}, err
	}
	entries, err := v.tree(ctx, branch)
	if err != nil {
		return appendResult{}, err
	}
	full := path.Join(v.root, name)
	for _, entry := range entries {
		if entry.Path == full {
			return appendResult{}, errors.New("vault path already exists")
		}
	}
	sha, err := v.write(ctx, full, writeRequest{
		Message: "Add image to Obsidian vault",
		Content: base64.StdEncoding.EncodeToString(raw),
		Branch:  branch,
	})
	return appendResult{Path: name, Branch: branch, Commit: sha, Created: true}, err
}

const maxFileBytes = 8 << 20

func (v vault) uploadFile(ctx context.Context, name, encoded string) (appendResult, error) {
	if !validNotePath(name) {
		return appendResult{}, errors.New("file path must be visible and relative to the vault")
	}
	if len(encoded) > base64.StdEncoding.EncodedLen(maxFileBytes) {
		return appendResult{}, errors.New("encoded file exceeds 8 MiB decoded limit")
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(raw) == 0 || len(raw) > maxFileBytes {
		return appendResult{}, errors.New("file data must be nonempty, valid base64 up to 8 MiB")
	}
	branch, err := v.resolveBranch(ctx)
	if err != nil {
		return appendResult{}, err
	}
	entries, err := v.tree(ctx, branch)
	if err != nil {
		return appendResult{}, err
	}
	full := path.Join(v.root, name)
	for _, entry := range entries {
		switch {
		case entry.Path == full:
			return appendResult{}, errors.New("vault path already exists")
		case strings.HasPrefix(full, entry.Path+"/") && (entry.Type != "tree" || entry.Mode != "040000"):
			return appendResult{}, errors.New("file path must not cross a link or non-folder entry")
		}
	}
	commit, err := v.write(ctx, full, writeRequest{
		Message: "Add file to Obsidian vault",
		Content: base64.StdEncoding.EncodeToString(raw),
		Branch:  branch,
	})
	if err != nil {
		return appendResult{}, err
	}
	return appendResult{Path: name, Branch: branch, Commit: commit, Created: true}, nil
}
