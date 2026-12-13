package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestGitHubVault(t *testing.T) {
	const existing = "# Today\r\nMeeting notes\r\n"
	const notePath = "Vault/Daily Notes/2026-12-14.md"
	now := time.Date(2026, 12, 13, 18, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		exists   bool
		conflict bool
	}{
		{name: "append existing", exists: true},
		{name: "create absent"},
		{name: "concurrent edit", exists: true, conflict: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer test-token" {
					t.Error("missing GitHub authorization")
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/repos/test/vault":
					_ = json.NewEncoder(w).Encode(map[string]string{"default_branch": "main"})
				case "/repos/test/vault/git/trees/main":
					if r.URL.Query().Get("recursive") != "1" {
						t.Error("recursive tree expected")
					}
					entries := []treeEntry{
						{Path: "Outside.md", Type: "blob", Mode: "100644", SHA: "outside", Size: 4},
						{Path: "Vault/Symlink.md", Type: "blob", Mode: "120000", SHA: "symlink", Size: 4},
					}
					if tc.exists {
						entries = append(entries, treeEntry{
							Path: notePath, Type: "blob", Mode: "100644", SHA: "old-sha", Size: len(existing),
						})
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"tree": entries})
				case "/repos/test/vault/git/blobs/old-sha":
					_ = json.NewEncoder(w).Encode(map[string]string{
						"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(existing)),
					})
				case "/repos/test/vault/contents/" + notePath:
					if r.Method != http.MethodPut {
						t.Error("PUT required")
					}
					var req writeRequest
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
						t.Error(err)
					}
					wantSHA, want := "", "- [ ] Buy groceries\n"
					if tc.exists {
						wantSHA, want = "old-sha", existing+"- [ ] Buy groceries\r\n"
					}
					raw, err := base64.StdEncoding.DecodeString(req.Content)
					if err != nil || string(raw) != want || req.SHA != wantSHA || req.Branch != "main" {
						t.Errorf("unexpected write %q, SHA=%q, branch=%q: %v", raw, req.SHA, req.Branch, err)
					}
					if tc.conflict {
						w.WriteHeader(http.StatusConflict)
						return
					}
					_, _ = w.Write([]byte(`{"commit":{"sha":"new-sha"}}`))
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			v, err := newVault(server.Client(), Config{
				Repository: "test/vault", Token: "test-token",
				VaultFolder: "Vault", DailyFolder: "Daily Notes", Timezone: "Asia/Jakarta",
			})
			if err != nil {
				t.Fatal(err)
			}
			v.base = server.URL + "/repos/test/vault"
			note, err := v.daily(t.Context(), now)
			if err != nil || note.Path != "Daily Notes/2026-12-14.md" || note.Exists != tc.exists {
				t.Fatalf("daily %+v: %v", note, err)
			}
			if tc.exists && note.Content != existing {
				t.Fatal("wrong daily note contents")
			}
			found, err := v.search(t.Context(), "meeting NOTES", 0)
			if err != nil {
				t.Fatal(err)
			}
			if tc.exists {
				if len(found.Matches) != 1 || found.Matches[0].Line != 2 || found.Matches[0].Path != note.Path {
					t.Fatalf("wrong search matches %+v", found)
				}
			} else if len(found.Matches) != 0 {
				t.Fatalf("matched outside the vault: %+v", found)
			}
			write, err := v.append(t.Context(), now, "- [ ] Buy groceries")
			if tc.conflict {
				if err == nil {
					t.Fatal("concurrent edit was overwritten")
				}
			} else if err != nil || write.Commit != "new-sha" || write.Created != !tc.exists {
				t.Fatalf("append %+v: %v", write, err)
			}
		})
	}
}
