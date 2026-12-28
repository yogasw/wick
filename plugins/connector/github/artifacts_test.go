package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/yogasw/wick/pkg/connector"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

const testHead = "0123456789abcdef0123456789abcdef01234567"

type artifactTransport func(*http.Request) (*http.Response, error)

func (f artifactTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func fixtureZIP(t *testing.T, large bool) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	f, err := w.CreateHeader(&zip.FileHeader{Name: "fixture.txt", Method: zip.Store})
	require.NoError(t, err)
	_, err = io.WriteString(f, "verified synthetic artifact")
	require.NoError(t, err)
	if large {
		_, err = f.Write(make([]byte, 7<<20))
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())
	return b.Bytes()
}

// Real TLS HTTP endpoints with a test transport mapping the public hosts to
// localhost. Production URL/redirect policy is unchanged; every real HTTP
// request is observed at the test server, including credential stripping.
func TestArtifactOperations(t *testing.T) {
	for _, tc := range []struct {
		name    string
		modify  string
		wantErr string
	}{
		{"success", "", ""},
		{"wrong run", "wrong-run", "does not belong"},
		{"wrong repo", "wrong-repo", "identity mismatch"},
		{"wrong commit", "wrong-commit", "commit SHA mismatch"},
		{"failed run", "failed-run", "successful completed"},
		{"expired", "expired", "expired"},
		{"large", "large", "50 MiB"},
		{"metadata mismatch", "metadata-digest", "expected digest"},
		{"no trusted digest", "no-digest", "provide expected_sha256"},
		{"caller digest", "caller-digest", ""},
		{"bad storage host", "bad-host", "not trusted"},
		{"second redirect", "second-redirect", "storage download failed"},
		{"wrong length", "wrong-length", "Content-Length mismatch"},
		{"stream overrun", "overrun", "size mismatch"},
		{"wrong digest", "wrong-bytes", "SHA256 mismatch"},
		{"truncated", "truncated", "interrupted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			archive := fixtureZIP(t, tc.name == "success")
			digest := fmt.Sprintf("%x", sha256.Sum256(archive))
			t.Setenv(wickplugin.EnvDataDir, t.TempDir())
			downloads := 0
			api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				require.Equal(t, "Bearer test-token", r.Header.Get("Authorization"))
				switch r.URL.Path {
				case "/repos/octocat/repository/actions/runs/123":
					conclusion, repo, head := "success", "octocat/repository", testHead
					if tc.modify == "failed-run" {
						conclusion = "failure"
					}
					if tc.modify == "wrong-repo" {
						repo = "other/repository"
					}
					if tc.modify == "wrong-commit" {
						head = strings.Repeat("a", 40)
					}
					json.NewEncoder(w).Encode(map[string]any{"id": 123, "repository": map[string]any{"id": 77, "full_name": repo}, "head_sha": head, "status": "completed", "conclusion": conclusion})
				case "/repos/octocat/repository/actions/runs/123/artifacts":
					require.Equal(t, "2", r.URL.Query().Get("page"))
					json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "artifacts": []any{map[string]any{"id": 456, "name": "fixture"}}})
				case "/repos/octocat/repository/actions/artifacts/456":
					run := 123
					if tc.modify == "wrong-run" {
						run = 124
					}
					size := len(archive)
					if tc.modify == "large" {
						size = artifactLimit + 1
					}
					metadataDigest := "sha256:" + digest
					if tc.modify == "metadata-digest" {
						metadataDigest = "sha256:" + strings.Repeat("a", 64)
					}
					if tc.modify == "no-digest" || tc.modify == "caller-digest" {
						metadataDigest = ""
					}
					json.NewEncoder(w).Encode(map[string]any{"id": 456, "name": "../../not-a-path", "size_in_bytes": size, "expired": tc.modify == "expired", "digest": metadataDigest, "workflow_run": map[string]any{"id": run, "repository_id": 77, "head_sha": testHead}})
				case "/repos/octocat/repository/actions/artifacts/456/zip":
					loc := "https://productionresultssa0.blob.core.windows.net/archive?sig=fixture"
					if tc.modify == "bad-host" {
						loc = "https://blob.core.windows.net.evil.invalid/archive?sig=SECRET"
					}
					w.Header().Set("Location", loc)
					w.WriteHeader(http.StatusFound)
				default:
					t.Errorf("unexpected API request: %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer api.Close()
			storage := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				downloads++
				require.Empty(t, r.Header.Get("Authorization"))
				require.Empty(t, r.Header.Get("Cookie"))
				require.Empty(t, r.Header.Get("Referer"))
				require.Equal(t, "fixture", r.URL.Query().Get("sig"))
				data := bytes.Clone(archive)
				switch tc.modify {
				case "second-redirect":
					w.Header().Set("Location", "https://evil.invalid/SECRET")
					w.WriteHeader(302)
					return
				case "wrong-length":
					data = append(data, 1)
				case "overrun":
					w.WriteHeader(200)
					w.(http.Flusher).Flush()
					data = append(data, 1)
				case "wrong-bytes":
					data[0] ^= 1
				case "truncated":
					w.Header().Set("Content-Length", fmt.Sprint(len(data)))
					data = data[:len(data)/2]
				}
				w.Write(data)
			}))
			defer storage.Close()
			client := &http.Client{Transport: artifactTransport(func(r *http.Request) (*http.Response, error) {
				clone := r.Clone(r.Context())
				var server *httptest.Server
				switch r.URL.Hostname() {
				case "api.github.com":
					server = api
				case "productionresultssa0.blob.core.windows.net":
					server = storage
				default:
					t.Errorf("unexpected download host %s", r.URL.Hostname())
					return nil, fmt.Errorf("unexpected host")
				}
				clone.URL.Host = strings.TrimPrefix(server.URL, "https://")
				return server.Client().Transport.RoundTrip(clone)
			})}
			input := map[string]string{"owner": "octocat", "repo": "repository", "run_id": "123", "artifact_id": "456", "page": "2", "expected_head_sha": testHead, "expected_sha256": digest}
			if tc.modify == "no-digest" {
				delete(input, "expected_sha256")
			}
			c := connector.NewCtx(context.Background(), "instance", map[string]string{"token": "test-token"}, input, client, nil, nil)
			c.SetCallerUserID("user")
			if tc.modify == "" {
				listed, err := listRunArtifacts(c)
				require.NoError(t, err)
				require.Len(t, listed.(artifactListing).Artifacts, 1)
				info, err := getRunArtifact(c)
				require.NoError(t, err)
				require.Equal(t, int64(456), info.(artifactInfo).ID)
			}
			out, err := downloadRunArtifact(c)
			stage := filepath.Join(wickplugin.DataDir(Key), "actions-artifacts")
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.NotContains(t, err.Error(), "SECRET")
				require.NotContains(t, err.Error(), "test-token")
				entries, _ := os.ReadDir(stage)
				for _, entry := range entries {
					require.Equal(t, ".stage.lock", entry.Name())
				}
				return
			}
			require.NoError(t, err)
			require.Equal(t, 1, downloads)
			result := out.(map[string]any)
			path := result["path"].(string)
			require.Equal(t, stage, filepath.Dir(path))
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, archive, data)
			require.Equal(t, digest, result["sha256"])
			require.Equal(t, int64(len(archive)), result["bytes"])
			entries, err := os.ReadDir(stage)
			require.NoError(t, err)
			require.Len(t, entries, 2)
		})
	}
}

func TestArtifactScopeAndStoragePolicy(t *testing.T) {
	for _, input := range []map[string]string{
		{"owner": "a/b", "repo": "repo", "run_id": "1"},
		{"owner": "owner", "repo": "..", "run_id": "1"},
		{"owner": "owner", "repo": "repo", "run_id": "1/zip"},
		{"owner": "owner", "repo": "repo", "run_id": "0"},
	} {
		_, _, err := artifactScope(newCtx(map[string]string{"token": "test"}, input))
		require.Error(t, err)
	}
	c := newCtx(map[string]string{"base_url": "https://external.invalid", "token": "test"}, map[string]string{"owner": "owner", "repo": "repo", "run_id": "1"})
	_, _, err := artifactScope(c)
	require.Error(t, err)
	c = newCtx(map[string]string{"token": "test"}, map[string]string{"owner": "owner", "repo": "repo", "run_id": "1", "artifact_id": "2"})
	_, err = downloadRunArtifact(c)
	require.ErrorContains(t, err, "authenticated Wick caller")
}

func TestArtifactStageRetentionAndZIPValidation(t *testing.T) {
	root, err := openArtifactStage(filepath.Join(t.TempDir(), "artifacts"))
	require.NoError(t, err)
	defer root.Close()
	owner := strings.Repeat("a", 64)
	ownOld := owner + "-" + strings.Repeat("b", 32) + ".zip"
	foreign := strings.Repeat("c", 64) + "-" + strings.Repeat("b", 32) + ".zip"
	unrelated := "keep.txt"
	for _, name := range []string{ownOld, foreign, unrelated} {
		require.NoError(t, root.WriteFile(name, []byte("old"), 0600))
		now := time.Now().Add(-48 * time.Hour)
		require.NoError(t, os.Chtimes(filepath.Join(root.Name(), name), now, now))
	}
	require.NoError(t, reserveArtifactStage(root, owner, 100, time.Now()))
	_, err = root.Stat(ownOld)
	require.ErrorIs(t, err, os.ErrNotExist)
	for _, name := range []string{foreign, unrelated} {
		_, err = root.Stat(name)
		require.NoError(t, err)
	}
	bad := []byte("not a zip")
	_, err = saveVerifiedArtifact(root, owner, bytes.NewReader(bad), int64(len(bad)), fmt.Sprintf("%x", sha256.Sum256(bad)))
	require.ErrorContains(t, err, "valid ZIP")
	entries, err := os.ReadDir(root.Name())
	require.NoError(t, err)
	require.Len(t, entries, 2)
}

func TestArtifactStageLockAndCap(t *testing.T) {
	root, err := openArtifactStage(filepath.Join(t.TempDir(), "artifacts"))
	require.NoError(t, err)
	defer root.Close()
	first, err := acquireArtifactStageLock(root)
	require.NoError(t, err)
	_, err = acquireArtifactStageLock(root)
	require.ErrorContains(t, err, "busy")
	require.NoError(t, first.Close())
	second, err := acquireArtifactStageLock(root)
	require.NoError(t, err)
	defer second.Close()
	owner := strings.Repeat("a", 64)
	big := owner + "-" + strings.Repeat("1", 32) + ".zip"
	f, err := root.OpenFile(big, os.O_CREATE|os.O_RDWR|os.O_EXCL, 0600)
	require.NoError(t, err)
	require.NoError(t, f.Truncate(artifactStageLimit))
	require.NoError(t, f.Close())
	require.ErrorContains(t, reserveArtifactStage(root, owner, 1, time.Now()), "quota")
	for _, tc := range []struct {
		config string
		size   int64
		valid  bool
	}{{"", artifactLimit, true}, {"0", artifactLimit, true}, {"7", 7 << 20, true}, {"51", 0, false}, {"invalid", 0, false}} {
		c := newCtx(map[string]string{"artifact_max_mb": tc.config}, nil)
		size, err := configuredArtifactLimit(c)
		if tc.valid {
			require.NoError(t, err)
			require.Equal(t, tc.size, size)
		} else {
			require.Error(t, err)
		}
	}
}
