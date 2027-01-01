package snapshotstream

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
)

type AuthorizeChunkRequest func(context.Context, string, string, chunkwire.Intent, func(context.Context, []byte) error) error

type httpChunkTransport struct {
	endpoint  *url.URL
	client    *http.Client
	authorize AuthorizeChunkRequest
	// Only an authenticated successful Begin for this exact manifest can
	// enable the compact protocol or prove existing verified progress.
	ensureDigest       string
	ensureProgress     string
	batchSize          int
	batchSupported     bool
	fastBatches        int
	lastCompactLatency time.Duration
	backedOff          bool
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
	t.ensureDigest, t.ensureProgress = "", ""
	t.batchSize, t.fastBatches, t.batchSupported = 1, 0, false
	var protocol, progress string
	_, _, err = t.requestWithHeaders(ctx, m, chunkwire.Intent{Action: "begin", ManifestSHA256: d}, raw, http.StatusNoContent, func(h http.Header) {
		protocol, progress = h.Get("Wick-Chunk-Ensure"), h.Get("Wick-Chunk-Progress")
	})
	if err != nil {
		return err
	}
	if protocol == "v1" || protocol == "v2" {
		if len(progress) != len(m.ChunkSHA256s) || len(progress) == 0 {
			return errors.New("invalid compact chunk progress")
		}
		for _, phase := range progress {
			if phase < '0' || phase > '3' {
				return errors.New("invalid compact chunk phase")
			}
		}
		t.ensureDigest, t.ensureProgress = d, progress
		if protocol == "v2" {
			t.batchSize, t.batchSupported = 2, true
		}
	}
	return nil
}
func (t *httpChunkTransport) Ensure(ctx context.Context, m ChunkManifest, d string, index int, chunk []byte) error {
	if index < 0 || index >= len(m.ChunkSHA256s) || len(chunk) == 0 || len(chunk) > ChunkBytes {
		return errors.New("invalid chunk operation")
	}
	if t.ensureDigest == d && len(t.ensureProgress) == len(m.ChunkSHA256s) {
		// An authenticated begin is a snapshot of monotonic durable progress.
		// Commit still requires every exact chunk to be verified independently.
		if t.ensureProgress[index] == '3' {
			return nil
		}
		// No fallback after ambiguous errors. The same sealed spool and a new
		// authenticated begin reconcile completed chunks on a later retry.
		i := chunkwire.Intent{Action: "ensure", ManifestSHA256: d, Index: &index, ChunkSHA256: m.ChunkSHA256s[index]}
		err := t.compactRequest(ctx, m, i, chunk)
		if err == nil && t.batchSupported && t.batchSize == 1 && !t.backedOff {
			t.observeBatch(t.lastCompactLatency)
		}
		return err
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

// ResumeVerifiedPrefix reflects only the authenticated Begin for this
// exact manifest. The final signed receipt independently checks all chunks.
func (t *httpChunkTransport) ResumeVerifiedPrefix(m ChunkManifest, digest string) int {
	if t.ensureDigest != digest || len(t.ensureProgress) != len(m.ChunkSHA256s) {
		return 0
	}
	n := 0
	for n < len(t.ensureProgress) && t.ensureProgress[n] == '3' {
		n++
	}
	return n
}

// PreferredBatch groups unchanged ciphertext chunks, never reseals a spool.
// Restrict to contiguous unverified indices based on authenticated Begin.
func (t *httpChunkTransport) PreferredBatch(m ChunkManifest, digest string, index int) int {
	if t.ensureDigest != digest || t.batchSize < 2 || index < 0 ||
		index >= len(t.ensureProgress) || t.ensureProgress[index] == '3' {
		return 1
	}
	n := 1
	for n < t.batchSize && index+n < len(t.ensureProgress) && t.ensureProgress[index+n] != '3' {
		n++
	}
	return n
}

// Adjust only the bounded batch size, not the owner-signed request pace or
// proof sequence. A slow batch reduces memory/latency on the next request.
func (t *httpChunkTransport) observeBatch(elapsed time.Duration) {
	if elapsed > 15*time.Second {
		t.batchSize = max(1, t.batchSize/2)
		t.fastBatches = 0
	} else if elapsed < 6*time.Second {
		t.fastBatches++
		if t.fastBatches >= 2 {
			t.batchSize = min(4, t.batchSize+1)
			t.fastBatches = 0
		}
	} else {
		t.fastBatches = 0
	}
}

func (t *httpChunkTransport) EnsureBatch(ctx context.Context, m ChunkManifest, digest string, index, count int, body []byte) error {
	if count < 2 || count > 4 || count > t.PreferredBatch(m, digest, index) ||
		index < 0 || index+count > len(m.ChunkSHA256s) ||
		int64(len(body)) != min(int64(count*ChunkBytes), m.CipherBytes-int64(index*ChunkBytes)) {
		return errors.New("invalid compact chunk range")
	}
	h := sha256.Sum256([]byte(strings.Join(m.ChunkSHA256s[index:index+count], "")))
	i := chunkwire.Intent{Action: "ensure_range", ManifestSHA256: digest, Index: &index, ChunkSHA256: hex.EncodeToString(h[:]), Count: count}
	err := t.compactRequest(ctx, m, i, body)
	if err != nil {
		// An ambiguous result must be reconciled through a fresh Begin, not
		// by changing the manifest, protocol or silently repeating writes.
		return err
	}
	if !t.backedOff {
		t.observeBatch(t.lastCompactLatency)
	}
	return nil
}

// A request outcome is unknown after a network failure or transient
// upstream status. Only the whole exact-spool reconciliation may retry it.
var errChunkDeliveryUncertain = errors.New("private chunk delivery temporarily unconfirmed")

type chunkRateLimited struct{ delay time.Duration }

func (e *chunkRateLimited) Error() string { return "private chunk authority returned HTTP 429" }

func (t *httpChunkTransport) compactRequest(ctx context.Context, m ChunkManifest, i chunkwire.Intent, body []byte) error {
	t.backedOff = false
	_, _, err := t.request(ctx, m, i, body, http.StatusNoContent)
	var limited *chunkRateLimited
	if !errors.As(err, &limited) {
		return err
	}
	// A reviewed admission 429 carries a bounded Retry-After. Back off and
	// obtain a fresh exact proof for the same idempotent request once.
	t.backedOff = true
	t.batchSize = max(1, t.batchSize/2)
	t.fastBatches = 0
	timer := time.NewTimer(limited.delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
	}
	_, _, err = t.request(ctx, m, i, body, http.StatusNoContent)
	return err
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
func (t *httpChunkTransport) request(ctx context.Context, m ChunkManifest, i chunkwire.Intent, body []byte, expected int) ([]byte, bool, error) {
	return t.requestWithHeaders(ctx, m, i, body, expected, nil)
}

func (t *httpChunkTransport) requestWithHeaders(ctx context.Context, m ChunkManifest, i chunkwire.Intent, body []byte, expected int, captureHeaders func(http.Header)) (response []byte, absent bool, err error) {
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
	if i.Action == "stage" || i.Action == "ensure" || i.Action == "ensure_range" {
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
				if i.Action == "stage" || i.Action == "ensure" || i.Action == "ensure_range" {
					typ = "application/octet-stream"
				}
				req.Header.Set("Content-Type", typ)
			}
			started := time.Now()
			resp, err := t.client.Do(req)
			if i.Action == "ensure" || i.Action == "ensure_range" {
				t.lastCompactLatency = time.Since(started)
			}
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return errChunkDeliveryUncertain
			}
			defer resp.Body.Close()
			if i.Action == "receipt" && resp.StatusCode == http.StatusNotFound && resp.Header.Get("Wick-Chunk-Status") == "absent" {
				absent = true
				return nil
			}
			if resp.StatusCode != expected {
				if resp.StatusCode == http.StatusTooManyRequests && (i.Action == "ensure" || i.Action == "ensure_range") {
					if seconds, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && seconds >= 1 && seconds <= 60 {
						return &chunkRateLimited{delay: time.Duration(seconds) * time.Second}
					}
				}
				switch resp.StatusCode {
				case http.StatusRequestTimeout, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
					return fmt.Errorf("%w: HTTP %d", errChunkDeliveryUncertain, resp.StatusCode)
				}
				return fmt.Errorf("private chunk authority returned HTTP %d", resp.StatusCode)
			}
			if captureHeaders != nil {
				captureHeaders(resp.Header)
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

// ChunkDeliveryCause names why a chunk delivery failed with a fixed label for
// logs and stop reasons; it never includes request or provider text.
func ChunkDeliveryCause(err error) string {
	var limited *chunkRateLimited
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.DeadlineExceeded):
		return "request timed out"
	case errors.Is(err, context.Canceled):
		return "request cancelled"
	case errors.Is(err, errChunkDeliveryUncertain):
		return "delivery uncertain (transport, timeout or 5xx)"
	case errors.As(err, &limited):
		return "rate limited"
	case strings.HasPrefix(err.Error(), "private chunk authority returned HTTP "):
		return "authority " + strings.TrimPrefix(err.Error(), "private chunk authority returned ")
	case err.Error() == "private chunk authorization failed":
		return "device proof unavailable"
	}
	return "refused"
}
