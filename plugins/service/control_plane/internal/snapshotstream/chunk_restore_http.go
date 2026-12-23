package snapshotstream

import (
	"bytes"
	"context"
	"crypto/ecdsa"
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
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
)

// RenewHTTPChunkRestore obtains a fresh (or still-valid idempotent) receipt
// for the independently scoped committed manifest as the enrolled receiver.
// Only a valid pinned-key receipt yields a reader. Each subsequent read uses
// a fresh enrolled receiver proof for one exact immutable index and digest;
// the reader never accepts an arbitrary URL, bucket, object key, redirect,
// absent marker, or synthetic v3 single-object grant. The returned callback
// still belongs inside CheckChunkedRestore and cannot replace its independent
// live local policy, ciphertext, AEAD and database validation.
func RenewHTTPChunkRestore(ctx context.Context, endpoint string, client *http.Client,
	expected BaselineIntent, m ChunkManifest, key *ecdsa.PublicKey, now func() time.Time,
	authorize AuthorizeChunkRequest) (*ChunkReceipt, OpenImmutableChunk, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" ||
		u.ForceQuery || u.Fragment != "" || u.RawPath != "" || u.Opaque != "" || u.Path == "/" ||
		u.Path == "" || path.Clean(u.Path) != u.Path || authorize == nil || key == nil || now == nil ||
		!restoreManifestMatches(m, expected) {
		return nil, nil, errors.New("invalid private restore endpoint or manifest")
	}
	// Retain exact canonical manifest bytes and never trust caller-controlled
	// per-read metadata. The caller must not concurrently mutate input.
	m.ChunkSHA256s = append([]string(nil), m.ChunkSHA256s...)
	digest, err := chunkManifestDigest(m)
	if err != nil {
		return nil, nil, err
	}
	if _, err := immutableChunkRequest(m, digest, len(m.ChunkSHA256s)-1); err != nil {
		return nil, nil, err
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return nil, nil, err
	}
	t := chunkRestoreHTTP{endpoint: u, client: baselinePrivateHTTPClient(client), authorize: authorize,
		workspace: m.Workspace, receiver: m.Receiver}
	i := chunkwire.Intent{Action: "renew_receipt", ManifestSHA256: digest}
	response, err := t.request(ctx, i, raw, 0)
	if err != nil {
		return nil, nil, err
	}
	rec, err := decodeStrictRestoreReceipt(response)
	if err != nil {
		return nil, nil, err
	}
	if err := verifyChunkReceipt(now(), key, m, digest, rec); err != nil {
		return nil, nil, err
	}
	// Own a second copy of the verified receipt so accidental mutation of
	// the returned receipt cannot change the reader's authorization basis.
	stable, err := decodeStrictRestoreReceipt(response)
	if err != nil {
		return nil, nil, err
	}
	open := func(ctx context.Context, e ImmutableChunkRequest) (io.ReadCloser, error) {
		if e.Index < 0 || e.Index >= len(m.ChunkSHA256s) {
			return nil, errors.New("invalid immutable restore index")
		}
		want, err := immutableChunkRequest(m, digest, e.Index)
		if err != nil || want != e {
			return nil, errors.New("immutable chunk outside renewed manifest")
		}
		if err := verifyChunkReceipt(now(), key, m, digest, stable); err != nil {
			return nil, err
		}
		index := e.Index
		i := chunkwire.Intent{Action: "read_chunk", ManifestSHA256: digest, Index: &index, ChunkSHA256: e.SHA256}
		body, err := t.request(ctx, i, nil, e.Bytes)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(body)
		if hex.EncodeToString(sum[:]) != e.SHA256 {
			clear(body)
			return nil, errors.New("private immutable chunk digest mismatch")
		}
		if err := verifyChunkReceipt(now(), key, m, digest, stable); err != nil {
			clear(body)
			return nil, err
		}
		return &restoreChunkReader{data: body, Reader: bytes.NewReader(body)}, nil
	}
	return rec, open, nil
}

// The authorization submit callback completes the entire bounded HTTP
// response synchronously; no bearer/proof remains in an open response body.
type restoreChunkReader struct {
	*bytes.Reader
	data []byte
}

func (r *restoreChunkReader) Close() error {
	clear(r.data)
	r.data = nil
	r.Reader.Reset(nil)
	return nil
}

func decodeStrictRestoreReceipt(raw []byte) (*ChunkReceipt, error) {
	// Only the signed claims and signature are accepted. JSON duplicate
	// names are rejected as well, rather than interpreted last-value-wins.
	d := json.NewDecoder(bytes.NewReader(raw))
	tok, err := d.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, errors.New("invalid private restore receipt")
	}
	rec := new(ChunkReceipt)
	seen := map[string]bool{}
	for d.More() {
		tok, err := d.Token()
		name, ok := tok.(string)
		if err != nil || !ok || seen[name] {
			return nil, errors.New("invalid private restore receipt")
		}
		seen[name] = true
		switch name {
		case "claims":
			err = d.Decode(&rec.Claims)
		case "signature":
			err = d.Decode(&rec.Signature)
		default:
			return nil, errors.New("invalid private restore receipt")
		}
		if err != nil {
			return nil, errors.New("invalid private restore receipt")
		}
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') {
		return nil, errors.New("invalid private restore receipt")
	}
	if _, err := d.Token(); err != io.EOF || len(seen) != 2 ||
		len(rec.Claims) != 16 || len(rec.Signature) == 0 || len(rec.Signature) > 80 {
		return nil, errors.New("invalid private restore receipt")
	}
	for _, claim := range rec.Claims {
		if len(claim) == 0 || len(claim) > 1024 {
			return nil, errors.New("invalid private restore receipt")
		}
	}
	return rec, nil
}

type chunkRestoreHTTP struct {
	endpoint            *url.URL
	client              *http.Client
	authorize           AuthorizeChunkRequest
	workspace, receiver string
}

func (t chunkRestoreHTTP) request(ctx context.Context, i chunkwire.Intent, body []byte, amount int64) ([]byte, error) {
	i.Workspace = t.workspace
	i.ActorNode = t.receiver
	if !i.Valid() || (i.Action != "renew_receipt" && i.Action != "read_chunk") ||
		(i.Action == "renew_receipt" && (len(body) == 0 || len(body) > chunkManifestLimit || amount != 0)) ||
		(i.Action == "read_chunk" && (body != nil || amount <= 0 || amount > ChunkBytes)) {
		return nil, errors.New("invalid recipient restore operation")
	}
	rawIntent, err := json.Marshal(i)
	if err != nil || len(rawIntent) > 1536 {
		return nil, errors.New("invalid recipient restore proof intent")
	}
	u := *t.endpoint
	u.Path += "/" + i.Action
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var response []byte
	var requestErr error
	submitted := false
	authErr := t.authorize(ctx, t.workspace, t.receiver, i, func(proofCtx context.Context, credential []byte) error {
		if submitted {
			requestErr = errors.New("restore proof submitted more than once")
			return requestErr
		}
		submitted = true
		requestErr = func() error {
			if proofCtx == nil || len(credential) == 0 || len(credential) > 4096 {
				return errors.New("invalid private recipient proof")
			}
			reqCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			stop := context.AfterFunc(proofCtx, cancel)
			defer stop()
			if err := proofCtx.Err(); err != nil {
				return err
			}
			var rdr io.Reader
			if body != nil {
				rdr = bytes.NewReader(body)
			}
			req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, u.String(), rdr)
			if err != nil {
				return errors.New("private restore request failed")
			}
			req.Header.Set("Wick-Chunk-Credential", base64.RawURLEncoding.EncodeToString(credential))
			req.Header.Set("Wick-Chunk-Intent", base64.RawURLEncoding.EncodeToString(rawIntent))
			// Forbid transparent decompression, exact chunk content encoding.
			req.Header.Set("Accept-Encoding", "identity")
			if body != nil {
				req.ContentLength = int64(len(body))
				req.GetBody = nil
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Accept", "application/json")
			} else {
				req.Header.Set("Accept", "application/octet-stream")
			}
			resp, err := t.client.Do(req)
			if err != nil {
				return errors.New("private restore request failed")
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return fmt.Errorf("private restore authority returned HTTP %d", resp.StatusCode)
			}
			if enc := resp.Header.Get("Content-Encoding"); resp.Uncompressed || (enc != "" && enc != "identity") {
				return errors.New("unexpected private restore content encoding")
			}
			if amount > 0 {
				if resp.Header.Get("Content-Type") != "application/octet-stream" || resp.ContentLength != amount {
					return errors.New("private restore response length or type mismatch")
				}
				data := make([]byte, amount)
				if _, err := io.ReadFull(resp.Body, data); err != nil {
					clear(data)
					return errors.New("truncated private immutable chunk")
				}
				var extra [1]byte
				if _, err := io.ReadFull(resp.Body, extra[:]); err != io.EOF {
					clear(data)
					return errors.New("private immutable chunk has trailing or unreadable data")
				}
				response = data
			} else {
				if resp.Header.Get("Content-Type") != "application/json" {
					return errors.New("unexpected private restore receipt type")
				}
				raw, err := io.ReadAll(io.LimitReader(resp.Body, baselineReceiptLimit+1))
				if err != nil || len(raw) > baselineReceiptLimit {
					return errors.New("invalid private restore receipt response")
				}
				response = raw
			}
			return nil
		}()
		return requestErr
	})
	if authErr != nil || !submitted || requestErr != nil {
		clear(response)
		if requestErr != nil {
			return nil, requestErr
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("private restore authorization failed")
	}
	return response, nil
}
