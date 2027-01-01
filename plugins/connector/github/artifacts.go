package main

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/yogasw/wick/pkg/connector"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

// Artifact downloads are intentionally host-side, not FileOutput: external MCP
// clients may have no agent session and plugin FileOutput transports base64.
const artifactLimit = 50 << 20
const artifactStageLimit = 256 << 20
const artifactRetention = 24 * time.Hour

var commitPattern = regexp.MustCompile(`^[a-fA-F0-9]{40}$`)
var digestPattern = regexp.MustCompile(`^[a-fA-F0-9]{64}$`)
var stagedArtifactPattern = regexp.MustCompile(`^[a-f0-9]{64}-[a-f0-9]{32}\.zip(?:\.part)?$`)

type ListRunArtifactsInput struct {
	Owner   string `wick:"required;desc=Repository owner."`
	Repo    string `wick:"required;desc=Repository name."`
	RunID   int64  `wick:"required;desc=Workflow run ID."`
	Page    int    `wick:"desc=Page number (default 1)."`
	PerPage int    `wick:"desc=Results per page (default 30, maximum 100)."`
}

type GetRunArtifactInput struct {
	Owner      string `wick:"required;desc=Repository owner."`
	Repo       string `wick:"required;desc=Repository name."`
	RunID      int64  `wick:"required;desc=Expected workflow run ID."`
	ArtifactID int64  `wick:"required;desc=Exact artifact ID from list_run_artifacts."`
}

type DownloadRunArtifactInput struct {
	Owner           string `wick:"required;desc=Repository owner."`
	Repo            string `wick:"required;desc=Repository name."`
	RunID           int64  `wick:"required;desc=Successful workflow run ID."`
	ArtifactID      int64  `wick:"required;desc=Exact artifact ID from list_run_artifacts."`
	ExpectedHeadSHA string `wick:"desc=Optional exact 40-character workflow commit SHA."`
	ExpectedSHA256  string `wick:"desc=Optional expected ZIP SHA256, required if GitHub has no digest."`
}

type artifactRun struct {
	ID         int64 `json:"id"`
	Repository struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
	} `json:"repository"`
	HeadSHA    string `json:"head_sha"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

type artifactInfo struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Size        int64  `json:"size_in_bytes"`
	Expired     bool   `json:"expired"`
	Expires     string `json:"expires_at"`
	Digest      string `json:"digest"`
	WorkflowRun struct {
		ID      int64  `json:"id"`
		RepoID  int64  `json:"repository_id"`
		HeadSHA string `json:"head_sha"`
	} `json:"workflow_run"`
}

type artifactListing struct {
	Total     int64          `json:"total_count"`
	Artifacts []artifactInfo `json:"artifacts"`
}

// The download flow only accepts github.com's API, never a caller URL or
// arbitrary Enterprise endpoint. Other existing Enterprise operations retain
// their original behavior.
func artifactScope(c *connector.Ctx) (string, int64, error) {
	base := strings.TrimRight(strings.TrimSpace(c.Cfg("base_url")), "/")
	if base != "" && base != defaultBaseURL {
		return "", 0, errors.New("Actions artifact staging supports github.com API only")
	}
	owner, repo, err := requireOwnerRepo(c)
	if err != nil {
		return "", 0, err
	}
	if len(owner) > 39 || len(repo) > 100 || checkRepoName(owner, repo) != nil {
		return "", 0, errors.New("invalid GitHub repository owner or name")
	}
	runID, err := positiveArtifactID(c.Input("run_id"))
	if err != nil {
		return "", 0, errors.New("invalid workflow run ID")
	}
	return "/repos/" + owner + "/" + repo, runID, nil
}

func positiveArtifactID(raw string) (int64, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("ID must be a positive integer")
	}
	return id, nil
}

// Do not let the transport follow redirects with credentials or expose an
// error containing a presigned URL. A fresh request carries no token to storage.
func artifactHTTP(c *connector.Ctx, ctx context.Context, target string, authenticated bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, errors.New("invalid artifact request")
	}
	req.Header.Set("Accept-Encoding", "identity")
	if authenticated {
		token := strings.TrimSpace(c.Cfg("token"))
		if token == "" {
			return nil, errors.New("token is not configured for this connector instance")
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	}
	client := *c.HTTP
	client.Jar = nil
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("GitHub artifact HTTP request failed (network error or timeout)")
	}
	return resp, nil
}

func artifactJSON(c *connector.Ctx, ctx context.Context, path string, dst any) error {
	resp, err := artifactHTTP(c, ctx, defaultBaseURL+path, true)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return &apiError{Status: resp.StatusCode, Message: "Actions metadata request failed"}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
	if err != nil || len(body) > 4<<20 {
		return errors.New("Actions metadata response unreadable or too large")
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return errors.New("invalid Actions metadata response")
	}
	return nil
}

func readArtifactRun(c *connector.Ctx, ctx context.Context, scope string, id int64) (artifactRun, error) {
	var run artifactRun
	err := artifactJSON(c, ctx, fmt.Sprintf("%s/actions/runs/%d", scope, id), &run)
	if err != nil {
		return run, err
	}
	expected := strings.TrimPrefix(scope, "/repos/")
	if run.ID != id || run.Repository.ID <= 0 || !strings.EqualFold(run.Repository.FullName, expected) || !commitPattern.MatchString(run.HeadSHA) {
		return run, errors.New("GitHub workflow run identity mismatch")
	}
	return run, nil
}

func readRunArtifact(c *connector.Ctx, ctx context.Context, scope string, run artifactRun, id int64) (artifactInfo, error) {
	var info artifactInfo
	err := artifactJSON(c, ctx, fmt.Sprintf("%s/actions/artifacts/%d", scope, id), &info)
	if err != nil {
		return info, err
	}
	if info.ID != id || info.WorkflowRun.ID != run.ID || info.WorkflowRun.RepoID != run.Repository.ID || !strings.EqualFold(info.WorkflowRun.HeadSHA, run.HeadSHA) {
		return info, errors.New("artifact does not belong to the exact workflow run and repository")
	}
	return info, nil
}

func listRunArtifacts(c *connector.Ctx) (any, error) {
	scope, runID, err := artifactScope(c)
	if err != nil {
		return nil, err
	}
	page, perPage := firstNonZero(c.InputInt("page"), 1), firstNonZero(c.InputInt("per_page"), 30)
	if page < 1 || perPage < 1 || perPage > 100 {
		return nil, errors.New("invalid pagination")
	}
	ctx, cancel := context.WithTimeout(c.Context(), 30*time.Second)
	defer cancel()
	var result artifactListing
	// The run-specific endpoint enforces scope. Individual metadata is verified
	// again before any download (list may omit workflow_run on older responses).
	err = artifactJSON(c, ctx, fmt.Sprintf("%s/actions/runs/%d/artifacts?page=%d&per_page=%d", scope, runID, page, perPage), &result)
	return result, err
}

func getRunArtifact(c *connector.Ctx) (any, error) {
	scope, runID, err := artifactScope(c)
	if err != nil {
		return nil, err
	}
	id, err := positiveArtifactID(c.Input("artifact_id"))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.Context(), 30*time.Second)
	defer cancel()
	run, err := readArtifactRun(c, ctx, scope, runID)
	if err != nil {
		return nil, err
	}
	return readRunArtifact(c, ctx, scope, run, id)
}

func artifactExpectedDigest(info artifactInfo, requested string) (string, error) {
	supplied := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(requested, "sha256:")))
	if supplied != "" && !digestPattern.MatchString(supplied) {
		return "", errors.New("expected_sha256 must be a SHA256 digest")
	}
	upstream := strings.ToLower(strings.TrimSpace(info.Digest))
	if upstream != "" {
		if !strings.HasPrefix(upstream, "sha256:") || !digestPattern.MatchString(strings.TrimPrefix(upstream, "sha256:")) {
			return "", errors.New("invalid GitHub artifact digest")
		}
		upstream = strings.TrimPrefix(upstream, "sha256:")
		if supplied != "" && supplied != upstream {
			return "", errors.New("expected digest does not match GitHub metadata")
		}
		return upstream, nil
	}
	if supplied == "" {
		return "", errors.New("GitHub has no digest, provide expected_sha256 from a trusted source")
	}
	return supplied, nil
}

// GitHub documents *.actions.githubusercontent.com and *.blob.core.windows.net
// for workflow artifact storage. Accept only HTTPS, normal port, no userinfo,
// and a URL issued directly by api.github.com (never a second redirect).
func trustedArtifactLocation(u *url.URL) bool {
	if u == nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || (u.Port() != "" && u.Port() != "443") || u.RawQuery == "" {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return strings.HasSuffix(h, ".actions.githubusercontent.com") || strings.HasSuffix(h, ".blob.core.windows.net")
}

func downloadRunArtifact(c *connector.Ctx) (any, error) {
	scope, runID, err := artifactScope(c)
	if err != nil {
		return nil, err
	}
	id, err := positiveArtifactID(c.Input("artifact_id"))
	if err != nil {
		return nil, err
	}
	if c.CallerUserID() == "" || c.InstanceID() == "" {
		return nil, errors.New("artifact staging requires an authenticated Wick caller and connector instance")
	}
	expectedHead := strings.TrimSpace(c.Input("expected_head_sha"))
	if expectedHead != "" && !commitPattern.MatchString(expectedHead) {
		return nil, errors.New("expected_head_sha must be a full commit SHA")
	}
	ctx, cancel := context.WithTimeout(c.Context(), 2*time.Minute)
	defer cancel()
	run, err := readArtifactRun(c, ctx, scope, runID)
	if err != nil {
		return nil, err
	}
	if run.Status != "completed" || run.Conclusion != "success" {
		return nil, errors.New("artifact staging requires a successful completed workflow run")
	}
	if expectedHead != "" && !strings.EqualFold(expectedHead, run.HeadSHA) {
		return nil, errors.New("workflow commit SHA mismatch")
	}
	info, err := readRunArtifact(c, ctx, scope, run, id)
	if err != nil {
		return nil, err
	}
	limit, err := configuredArtifactLimit(c)
	if err != nil {
		return nil, err
	}
	if info.Expired || info.Size <= 0 || info.Size > limit {
		return nil, fmt.Errorf("artifact expired, empty, or exceeds %d MiB staging limit", limit>>20)
	}
	digest, err := artifactExpectedDigest(info, c.Input("expected_sha256"))
	if err != nil {
		return nil, err
	}
	resp, err := artifactHTTP(c, ctx, fmt.Sprintf("%s%s/actions/artifacts/%d/zip", defaultBaseURL, scope, id), true)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		return nil, &apiError{Status: resp.StatusCode, Message: "artifact download did not return expected GitHub redirect"}
	}
	loc, err := resp.Location()
	if err != nil || !trustedArtifactLocation(loc) {
		return nil, errors.New("GitHub artifact redirect destination is not trusted")
	}
	resp.Body.Close()
	// No archive bytes are returned via the connector result or written to the
	// run history. Serialize quota checks even across plugin processes.
	rootPath := filepath.Join(wickplugin.DataDir(Key), "actions-artifacts")
	root, err := openArtifactStage(rootPath)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	lock, err := acquireArtifactStageLock(root)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ownerKey := fmt.Sprintf("%x", sha256.Sum256([]byte(c.CallerUserID()+"\x00"+c.InstanceID())))
	if err := reserveArtifactStage(root, ownerKey, info.Size, time.Now()); err != nil {
		return nil, err
	}
	body, err := artifactHTTP(c, ctx, loc.String(), false)
	if err != nil {
		return nil, err
	}
	defer body.Body.Close()
	if body.StatusCode != http.StatusOK {
		return nil, &apiError{Status: body.StatusCode, Message: "artifact storage download failed"}
	}
	if body.ContentLength >= 0 && body.ContentLength != info.Size {
		return nil, errors.New("artifact Content-Length mismatch")
	}
	name, err := saveVerifiedArtifact(root, ownerKey, body.Body, info.Size, digest)
	if err != nil {
		return nil, err
	}
	return map[string]any{"path": filepath.Join(rootPath, name), "bytes": info.Size, "sha256": digest, "artifact_id": info.ID, "run_id": run.ID, "head_sha": run.HeadSHA, "name": info.Name, "format": "zip", "retention_hours": 24}, nil
}

func configuredArtifactLimit(c *connector.Ctx) (int64, error) {
	raw := strings.TrimSpace(c.Cfg("artifact_max_mb"))
	if raw == "" || raw == "0" {
		return artifactLimit, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > artifactLimit>>20 {
		return 0, errors.New("artifact_max_mb must be 1–50 MiB")
	}
	return int64(n) << 20, nil
}

// The OS releases the advisory lock on process exit. An existing lock file
// is deliberately retained so concurrent plugin workers never lock different
// inodes. A busy download returns promptly, rather than piling up requests.
func acquireArtifactStageLock(root *os.Root) (*os.File, error) {
	f, err := root.OpenFile(".stage.lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("open artifact staging lock: %w", err)
	}
	if err := tryArtifactStageLock(f); err != nil {
		f.Close()
		return nil, errors.New("artifact staging is busy, retry after the active download")
	}
	return f, nil
}

func openArtifactStage(path string) (*os.Root, error) {
	if err := os.MkdirAll(path, 0700); err != nil {
		return nil, fmt.Errorf("create private artifact staging: %w", err)
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("artifact staging must be a real directory")
	}
	if err := os.Chmod(path, 0700); err != nil {
		return nil, fmt.Errorf("protect artifact staging: %w", err)
	}
	return os.OpenRoot(path)
}

// Prune only recognized, expired files owned by this caller/instance. Foreign
// files and symlinks are not followed or removed. Quota is checked preflight.
func reserveArtifactStage(root *os.Root, owner string, size int64, now time.Time) error {
	entries, err := root.Open(".")
	if err != nil {
		return err
	}
	defer entries.Close()
	list, err := entries.ReadDir(-1)
	if err != nil {
		return err
	}
	var total int64
	for _, e := range list {
		if !stagedArtifactPattern.MatchString(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if strings.HasPrefix(e.Name(), owner+"-") && now.Sub(info.ModTime()) > artifactRetention {
			if err := root.Remove(e.Name()); err != nil {
				return err
			}
			continue
		}
		total += info.Size()
	}
	if total > artifactStageLimit-size {
		return errors.New("artifact staging quota reached, use or clean previously staged archives")
	}
	return nil
}

func saveVerifiedArtifact(root *os.Root, owner string, body io.Reader, size int64, digest string) (string, error) {
	if size <= 0 || size > artifactLimit {
		return "", errors.New("artifact size outside staging limit")
	}
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	name := owner + "-" + hex.EncodeToString(random) + ".zip"
	partial := name + ".part"
	f, err := root.OpenFile(partial, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	defer root.Remove(partial)
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(body, size+1))
	if err != nil {
		return "", errors.New("artifact download interrupted")
	}
	if n != size {
		return "", errors.New("downloaded artifact size mismatch")
	}
	if hex.EncodeToString(h.Sum(nil)) != digest {
		return "", errors.New("downloaded artifact SHA256 mismatch")
	}
	if _, err := zip.NewReader(f, n); err != nil {
		return "", errors.New("artifact is not a valid ZIP archive")
	}
	if err := f.Sync(); err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if err := root.Rename(partial, name); err != nil {
		return "", err
	}
	return name, nil
}
