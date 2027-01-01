package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type uploadRoundTripper func(*http.Request) (*http.Response, error)

func (f uploadRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func attachmentVault(t *testing.T, entries []treeEntry, wantName string, data []byte, status int) (vault, *int) {
	t.Helper()
	puts := 0
	reply := func(code int, content []byte) *http.Response {
		return &http.Response{StatusCode: code, Body: io.NopCloser(bytes.NewReader(content))}
	}
	client := &http.Client{Transport: uploadRoundTripper(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/example/vault/git/trees/preview":
			b, _ := json.Marshal(map[string]any{"tree": entries})
			return reply(200, b), nil
		case r.Method == http.MethodPut && r.URL.Path == "/repos/example/vault/contents/Vault/"+wantName:
			puts++
			var w writeRequest
			if err := json.NewDecoder(r.Body).Decode(&w); err != nil {
				t.Fatal(err)
			}
			got, err := base64.StdEncoding.DecodeString(w.Content)
			if err != nil || !bytes.Equal(got, data) || w.SHA != "" || w.Branch != "preview" {
				t.Fatalf("invalid write payload (%q, %q): %v", w.Branch, w.SHA, err)
			}
			return reply(status, []byte(`{"commit":{"sha":"new-commit"}}`)), nil
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			return reply(404, nil), nil
		}
	})}
	v, err := newVault(client, Config{Repository: "example/vault", Token: "fixture", Branch: "preview", VaultFolder: "Vault"})
	if err != nil {
		t.Fatal(err)
	}
	return v, &puts
}

func TestUploadFilePreservesNameAndBytes(t *testing.T) {
	name := "Infrastructure/test script.py"
	data := []byte{0x00, 0x10, 0x80, 0xff, '\r', '\n'}
	v, puts := attachmentVault(t, []treeEntry{{Path: "Vault/Infrastructure", Type: "tree", Mode: "040000"}}, name, data, 201)
	got, err := v.uploadFile(t.Context(), name, base64.StdEncoding.EncodeToString(data))
	if err != nil || *puts != 1 || !got.Created || got.Path != name || got.Commit != "new-commit" || got.Branch != "preview" {
		t.Fatalf("result=%+v writes=%d err=%v", got, *puts, err)
	}
}

func TestUploadFileRefusesUnsafePathsAndOverwrite(t *testing.T) {
	v, puts := attachmentVault(t, []treeEntry{
		{Path: "Vault/existing.py", Type: "blob", Mode: "100644"},
		{Path: "Vault/link", Type: "blob", Mode: "120000"},
		{Path: "Vault/folder", Type: "tree", Mode: "040000"},
		{Path: "Vault/mounted", Type: "commit", Mode: "160000"},
	}, "unused", nil, 201)

	for _, tc := range []struct{ name, encoded string }{
		{"../escape.py", "YWJj"}, {".obsidian/app.json", "YWJj"}, {"x/.git/config", "YWJj"},
		{"/outside.py", "YWJj"}, {"existing.py", "YWJj"}, {"link/file.py", "YWJj"},
		{"folder", "YWJj"}, {"mounted/file.py", "YWJj"}, {"new.py", "not:base64"},
		{"empty.py", ""}, {"large.zip", strings.Repeat("A", base64.StdEncoding.EncodedLen(maxFileBytes)+4)},
	} {
		if got, err := v.uploadFile(t.Context(), tc.name, tc.encoded); err == nil || got.Created {
			t.Fatalf("accepted invalid upload: %q result=%+v err=%v", tc.name, got, err)
		}
	}
	if *puts != 0 {
		t.Fatalf("invalid uploads wrote to vault: %d", *puts)
	}
}

func TestAttachmentCompatibilityAndWriteConflict(t *testing.T) {
	raw := []byte("bytes")
	v, puts := attachmentVault(t, nil, "test.png", raw, 201)
	if out, err := v.uploadImage(t.Context(), "test.png", base64.StdEncoding.EncodeToString(raw)); err != nil || !out.Created || *puts != 1 {
		t.Fatalf("existing image upload regressed, out=%+v err=%v", out, err)
	}
	v, puts = attachmentVault(t, nil, "new.zip", raw, http.StatusConflict)
	if out, err := v.uploadFile(t.Context(), "new.zip", base64.StdEncoding.EncodeToString(raw)); err == nil || out.Created || *puts != 1 {
		t.Fatalf("conflicting write wasn't reported correctly, out=%+v err=%v", out, err)
	}
}
