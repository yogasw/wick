package snapshotstream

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
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
)

type AuthorizeChunkRequest func(context.Context, string, string, chunkwire.Intent, func(context.Context, []byte) error) error

type httpChunkTransport struct {
	endpoint  *url.URL
	client    *http.Client
	authorize AuthorizeChunkRequest
}

func NewHTTPChunkTransport(endpoint string, client *http.Client, authorize AuthorizeChunkRequest) (ChunkTransport, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" || u.Opaque != "" || u.Path == "/" || u.Path == "" || path.Clean(u.Path) != u.Path || authorize == nil {
		return nil, errors.New("private chunk endpoint must use fixed HTTPS URL")
	}
	return &httpChunkTransport{endpoint: u, client: baselinePrivateHTTPClient(client), authorize: authorize}, nil
}

func (t *httpChunkTransport) Lookup(ctx context.Context, m ChunkManifest, d string) (*ChunkReceipt, error) {
	raw, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	response, absent, err := t.request(ctx, m, chunkwire.Intent{Action: "receipt", ManifestSHA256: d}, raw, http.StatusOK)
	if err != nil || absent {
		return nil, err
	}
	return decodeChunkHTTPReceipt(response)
}
func (t *httpChunkTransport) Begin(ctx context.Context, m ChunkManifest, d string) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, _, err = t.request(ctx, m, chunkwire.Intent{Action: "begin", ManifestSHA256: d}, raw, http.StatusNoContent)
	return err
}
func (t *httpChunkTransport) Ensure(ctx context.Context, m ChunkManifest, d string, index int, chunk []byte) error {
	if index < 0 || index >= len(m.ChunkSHA256s) || len(chunk) == 0 || len(chunk) > ChunkBytes {
		return errors.New("invalid chunk operation")
	}
	i := chunkwire.Intent{Action: "status", ManifestSHA256: d, Index: &index, ChunkSHA256: m.ChunkSHA256s[index]}
	raw, _, err := t.request(ctx, m, i, nil, http.StatusOK)
	if err != nil {
		return err
	}
	var status struct {
		Phase *int `json:"phase"`
	}
	if json.Unmarshal(raw, &status) != nil || status.Phase == nil || *status.Phase < 0 || *status.Phase > 3 {
		return errors.New("invalid chunk progress")
	}
	phases := []string{"stage", "promote", "verify"}
	for p := *status.Phase; p < len(phases); p++ {
		i.Action = phases[p]
		var body []byte
		if p == 0 {
			body = chunk
		}
		if _, _, err := t.request(ctx, m, i, body, http.StatusNoContent); err != nil {
			return err
		}
	}
	return nil
}
func (t *httpChunkTransport) Commit(ctx context.Context, m ChunkManifest, d string) (*ChunkReceipt, error) {
	raw, _, err := t.request(ctx, m, chunkwire.Intent{Action: "commit", ManifestSHA256: d}, nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	return decodeChunkHTTPReceipt(raw)
}
func decodeChunkHTTPReceipt(raw []byte) (*ChunkReceipt, error) {
	var r ChunkReceipt
	if json.Unmarshal(raw, &r) != nil || len(r.Claims) != 16 || len(r.Signature) == 0 || len(r.Signature) > 80 {
		return nil, errors.New("invalid private chunk receipt")
	}
	return &r, nil
}
func (t *httpChunkTransport) request(ctx context.Context, m ChunkManifest, i chunkwire.Intent, body []byte, expected int) (response []byte, absent bool, err error) {
	// The intent proof uses the same canonical string as the private receiver.
	i.Workspace = m.Workspace
	i.ActorNode = m.Sender
	intent, err := json.Marshal(i)
	if err != nil {
		return nil, false, err
	}
	if len(intent) > 1536 {
		return nil, false, errors.New("chunk intent too large")
	}
	u := *t.endpoint
	u.Path += "/" + i.Action
	method := http.MethodPost
	if i.Action == "stage" {
		method = http.MethodPut
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	submitted := false
	var requestErr error
	authErr := t.authorize(ctx, m.Workspace, m.Sender, i, func(proofCtx context.Context, credential []byte) error {
		if submitted {
			requestErr = errors.New("chunk proof submitted twice")
			return requestErr
		}
		submitted = true
		requestErr = func() error {
			if proofCtx == nil || len(credential) == 0 || len(credential) > 4096 {
				return errors.New("invalid private chunk credential")
			}
			reqCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			stop := context.AfterFunc(proofCtx, cancel)
			defer stop()
			if err := proofCtx.Err(); err != nil {
				return err
			}
			var rd io.Reader
			if body != nil {
				rd = bytes.NewReader(body)
			}
			req, err := http.NewRequestWithContext(reqCtx, method, u.String(), rd)
			if err != nil {
				return errors.New("private chunk request invalid")
			}
			req.Header.Set("Wick-Chunk-Credential", base64.RawURLEncoding.EncodeToString(credential))
			req.Header.Set("Wick-Chunk-Intent", base64.RawURLEncoding.EncodeToString(intent))
			req.Header.Set("Accept", "application/json")
			if body != nil {
				req.ContentLength = int64(len(body))
				req.GetBody = nil
				typ := "application/json"
				if i.Action == "stage" {
					typ = "application/octet-stream"
				}
				req.Header.Set("Content-Type", typ)
			}
			resp, err := t.client.Do(req)
			if err != nil {
				return errors.New("private chunk request failed")
			}
			defer resp.Body.Close()
			if i.Action == "receipt" && resp.StatusCode == http.StatusNotFound && resp.Header.Get("Wick-Chunk-Status") == "absent" {
				absent = true
				return nil
			}
			if resp.StatusCode != expected {
				return fmt.Errorf("private chunk authority returned HTTP %d", resp.StatusCode)
			}
			if expected == http.StatusNoContent {
				return nil
			}
			raw, err := io.ReadAll(io.LimitReader(resp.Body, baselineReceiptLimit+1))
			if err != nil || len(raw) > baselineReceiptLimit {
				return errors.New("invalid private chunk response")
			}
			response = raw
			return nil
		}()
		return requestErr
	})
	if authErr != nil || !submitted || requestErr != nil {
		if requestErr != nil {
			return nil, false, requestErr
		}
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		return nil, false, errors.New("private chunk authorization failed")
	}
	return response, absent, nil
}
