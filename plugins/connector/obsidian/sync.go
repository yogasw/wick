package main

import (
	"bytes"
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/yogasw/wick/pkg/connector"
)

var syncPanel = template.Must(template.New("sync").Parse(`
<section aria-label="Vault sync status" class="space-y-3">
  <button type="button" class="btn btn-secondary" data-op="test_sync">Test Sync</button>
  {{if .Error}}<p role="status">{{.Error}}</p>{{else}}
  <dl>
    <dt>Connection</dt><dd>GitHub repository and branch readable</dd>
    <dt>Repository visibility</dt><dd>{{.Visibility}}</dd>
    <dt>Branch</dt><dd><code>{{.Branch}}</code></dd>
    <dt>Latest GitHub commit</dt><dd><code>{{.Commit}}</code></dd>
    <dt>Daily note</dt><dd><code>{{.Note}}</code> · {{.Timezone}} · {{.NoteStatus}}</dd>
  </dl>
  {{end}}
  <p>This check reads GitHub metadata. Compare the commit with your local vault to check device sync. Write access is checked when you append a note.</p>
</section>`))

type syncStatus struct {
	Visibility string
	Branch     string
	Commit     string
	Note       string
	Timezone   string
	NoteStatus string
	Error      string
}

func testSync(c *connector.Ctx) (any, error) {
	v, err := openVault(c)
	var result syncStatus
	if err != nil {
		// Configuration errors contain fixed guidance, never submitted values.
		result.Error = err.Error()
	} else {
		ctx, cancel := context.WithTimeout(c.Context(), 12*time.Second)
		defer cancel()
		result, err = v.checkSync(ctx, time.Now())
		if err != nil {
			result.Error = syncError(err)
		}
	}
	var html bytes.Buffer
	if err := syncPanel.Execute(&html, result); err != nil {
		return nil, errors.New("cannot render vault sync status")
	}
	return map[string]string{"html": html.String()}, nil
}

func (v vault) checkSync(ctx context.Context, now time.Time) (syncStatus, error) {
	note, err := v.dailyPath(now)
	if err != nil {
		return syncStatus{}, err
	}
	var repo struct {
		DefaultBranch string `json:"default_branch"`
		Visibility    string `json:"visibility"`
	}
	if err := v.request(ctx, http.MethodGet, "", nil, &repo, 128<<10); err != nil {
		return syncStatus{}, err
	}
	branch := v.branch
	if branch == "" {
		branch = repo.DefaultBranch
	}
	if branch == "" {
		return syncStatus{}, errors.New("repository has no default branch")
	}
	var head struct {
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	if err := v.request(ctx, http.MethodGet, "/branches/"+url.PathEscape(branch), nil, &head, 128<<10); err != nil {
		return syncStatus{}, err
	}
	if head.Commit.SHA == "" {
		return syncStatus{}, errors.New("GitHub branch response is missing a commit")
	}
	entries, err := v.tree(ctx, head.Commit.SHA)
	if err != nil {
		return syncStatus{}, err
	}

	status := syncStatus{
		Visibility: repo.Visibility, Branch: branch, Commit: head.Commit.SHA,
		Note: path.Join(v.root, note), Timezone: v.location.String(),
		NoteStatus: "not present on GitHub yet",
	}
	for _, entry := range entries {
		if entry.Path != status.Note {
			continue
		}
		status.NoteStatus = "present on GitHub"
		if !entry.isMarkdown() || entry.Size > maxNoteBytes {
			status.NoteStatus = "present, but not a supported Markdown file"
		}
		break
	}
	return status, nil
}

func syncError(err error) string {
	switch {
	case errors.Is(err, apiError(http.StatusUnauthorized)):
		return "GitHub rejected the token. Check the saved credential."
	case errors.Is(err, apiError(http.StatusForbidden)), errors.Is(err, apiError(http.StatusTooManyRequests)):
		return "GitHub denied or rate-limited the request. Check token access and retry."
	case errors.Is(err, apiError(http.StatusNotFound)):
		return "GitHub could not find the configured repository or branch, or the token cannot access it."
	case strings.HasPrefix(err.Error(), "daily format"):
		return "The daily filename format produced an invalid path."
	default:
		return "The sync check could not complete. Check the saved configuration and try again."
	}
}
