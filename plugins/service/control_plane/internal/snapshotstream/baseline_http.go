package snapshotstream

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

const (
	baselineHTTPLimit     = 192 << 20
	baselineReceiptLimit = 8192
	baselineHTTPTimeout  = 10 * time.Minute
)

// BaselineHTTPRequest binds one fresh device proof to an exact private
// authority operation. Signatures, tokens and proof serialization are owned
// by the trusted enrollment adapter, not by the upload transport.
type BaselineHTTPRequest struct {
	Method   string
	URL      string
	Metadata string
}

// AuthorizeBaselineHTTPRequest calls submit once, synchronously, while the
// scoped proof is valid. Use a new sequence/proof for each lookup and upload.
// Neither the proof nor raw server error bodies should be logged or persisted.
type AuthorizeBaselineHTTPRequest func(context.Context, BaselineHTTPRequest, func(context.Context, string) error) error

type baselineWireManifest struct {
	Format             string `json:"format"`
	Workspace          string `json:"workspace"`
	Sender             string `json:"sender"`
	Receiver           string `json:"receiver"`
	Dataset            string `json:"dataset"`
	SnapshotID         string `json:"snapshotId"`
	KeyID              string `json:"keyId"`
	KeyEpoch           uint32 `json:"keyEpoch"`
	Generation         uint64 `json:"generation"`
	ExpectedGeneration uint64 `json:"expectedGeneration"`
	PlainBytes         int64  `json:"plainBytes"`
	CipherBytes        int64  `json:"cipherBytes"`
	CipherSHA256       string `json:"cipherSHA256"`
}

type baselineHTTPReceipt struct {
	Grant     StreamGrant `json:"grant"`
	Signature []byte      `json:"signature"`
}

// NewHTTPBaselineTransport builds a private authority client. The configured
// HTTPS URL is trusted local policy, not an URL returned by the server or
// caller-controlled upload metadata. The proof adapter and optional HTTP
// client must come from trusted local configuration. Use the resulting
// transport only with SendBaseline, which checks the authority signature and
// live policy before the caller can advance its checkpoint.
//
// POST <endpoint>/receipt looks up a signed immutable receipt. Only an
// authenticated 404 with Wick-Baseline-Status: absent permits PUT <endpoint>/ciphertext; otherwise the call
// returns without reading ciphertext. Neither request is automatically retried.
func NewHTTPBaselineTransport(endpoint string, client *http.Client, authorize AuthorizeBaselineHTTPRequest) (BaselineTransport, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" ||
		u.ForceQuery || u.Fragment != "" || u.RawPath != "" || u.Opaque != "" ||
		u.Path == "/" || u.Path == "" || path.Clean(u.Path) != u.Path || authorize == nil {
		return nil, errors.New("streaming baseline requires a fixed authenticated HTTPS endpoint")
	}
	c := baselinePrivateHTTPClient(client)
	urlFor := func(suffix string) string {
		v := *u
		v.Path += suffix
		return v.String()
	}
	return func(ctx context.Context, intent BaselineIntent, m ObjectManifest, body io.Reader) (StreamGrant, []byte, error) {
		if !validBaseline(intent) || m.Scope != intent.Scope || m.Format != Format || m.StorageRef != "" || body == nil ||
			m.CipherBytes <= m.Scope.PlainBytes || m.CipherBytes > ciphertextBudget(m.Scope.PlainBytes) || m.CipherBytes > baselineHTTPLimit {
			return StreamGrant{}, nil, errors.New("invalid private baseline manifest")
		}
		for _, value := range []string{m.Scope.Workspace, m.Scope.Sender, m.Scope.Receiver, m.Scope.Dataset, m.Scope.SnapshotID, m.Scope.KeyID} {
			if !component.MatchString(value) {
				return StreamGrant{}, nil, errors.New("invalid private baseline scope")
			}
		}
		digest, err := hex.DecodeString(m.Digest)
		if err != nil || len(digest) != 32 || hex.EncodeToString(digest) != m.Digest {
			return StreamGrant{}, nil, errors.New("invalid private baseline digest")
		}
		// These bytes are themselves proof input. Reuse the exact encoded
		// string in the request instead of reserializing after authorization.
		s := m.Scope
		encoded, err := json.Marshal(baselineWireManifest{Format: Format, Workspace: s.Workspace, Sender: s.Sender,
			Receiver: s.Receiver, Dataset: s.Dataset, SnapshotID: s.SnapshotID, KeyID: s.KeyID,
			KeyEpoch: intent.KeyEpoch, Generation: intent.Generation, ExpectedGeneration: intent.Generation - 1,
			PlainBytes: s.PlainBytes, CipherBytes: m.CipherBytes, CipherSHA256: m.Digest})
		if err != nil {
			return StreamGrant{}, nil, err
		}
		metadata := base64.RawURLEncoding.EncodeToString(encoded)
		ctx, cancel := context.WithTimeout(ctx, baselineHTTPTimeout)
		defer cancel()
		lookup, found, err := makeBaselineRequest(ctx, c, authorize, BaselineHTTPRequest{Method: http.MethodPost,
			URL: urlFor("/receipt"), Metadata: metadata}, nil, 0)
		if err != nil || found {
			return lookup.Grant, lookup.Signature, err
		}
		upload, _, err := makeBaselineRequest(ctx, c, authorize, BaselineHTTPRequest{Method: http.MethodPut,
			URL: urlFor("/ciphertext"), Metadata: metadata}, body, m.CipherBytes)
		return upload.Grant, upload.Signature, err
	}, nil
}

// Do not implicitly honor HTTP_PROXY/HTTPS_PROXY for private authorities.
// A transport provided by the trusted operator may explicitly use a proxy.
func baselinePrivateHTTPClient(configured *http.Client) *http.Client {
	c := &http.Client{}
	if configured != nil {
		c.Transport = configured.Transport
		c.Timeout = configured.Timeout
	}
	if c.Transport == nil {
		t := &http.Transport{ForceAttemptHTTP2: true}
		if defaults, ok := http.DefaultTransport.(*http.Transport); ok {
			t = defaults.Clone()
		}
		t.Proxy = nil
		c.Transport = t
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}

func makeBaselineRequest(ctx context.Context, c *http.Client, authorize AuthorizeBaselineHTTPRequest, op BaselineHTTPRequest,
	body io.Reader, contentBytes int64) (baselineHTTPReceipt, bool, error) {
	var receipt baselineHTTPReceipt
	var found, submitted bool
	var requestErr error
	authErr := authorize(ctx, op, func(proofCtx context.Context, proof string) error {
		if submitted {
			requestErr = errors.New("baseline request was submitted more than once")
			return requestErr
		}
		submitted = true
		requestErr = func() error {
			if proofCtx == nil || proof == "" || len(proof) > 4096 || strings.IndexFunc(proof, func(r rune) bool { return r < 32 || r > 126 }) >= 0 {
				return errors.New("invalid private baseline proof")
			}
			// A proof context may shorten, but must never extend, the outer
			// request deadline or detach it from caller cancellation.
			reqCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			stop := context.AfterFunc(proofCtx, cancel)
			defer stop()
			if err := proofCtx.Err(); err != nil {
				return err
			}
			req, err := http.NewRequestWithContext(reqCtx, op.Method, op.URL, body)
			if err != nil {
				return err
			}
			req.Header.Set("Wick-Baseline-Metadata", op.Metadata)
			req.Header.Set("Wick-Baseline-Proof", proof)
			req.Header.Set("Accept", "application/json")
			if body != nil {
				req.ContentLength = contentBytes
				req.Header.Set("Content-Type", "application/octet-stream")
				req.GetBody = nil
			}
			resp, err := c.Do(req)
			if err != nil {
				if cancelled := reqCtx.Err(); cancelled != nil {
					return cancelled
				}
				return errors.New("private baseline request failed")
			}
			defer resp.Body.Close()
			if body == nil && resp.StatusCode == http.StatusNotFound && resp.Header.Get("Wick-Baseline-Status") == "absent" {
				return nil
			}
			if resp.StatusCode != http.StatusOK {
				return fmt.Errorf("private baseline authority returned HTTP %d", resp.StatusCode)
			}
			raw, err := io.ReadAll(io.LimitReader(resp.Body, baselineReceiptLimit+1))
			if err != nil {
				return errors.New("private baseline receipt read failed")
			}
			if len(raw) > baselineReceiptLimit || json.Unmarshal(raw, &receipt) != nil ||
				len(receipt.Signature) == 0 || len(receipt.Signature) > 80 {
				return errors.New("invalid private baseline receipt")
			}
			found = true
			return nil
		}()
		return requestErr
	})
	if authErr != nil {
		if requestErr != nil {
			return baselineHTTPReceipt{}, false, requestErr
		}
		if cancelled := ctx.Err(); cancelled != nil {
			return baselineHTTPReceipt{}, false, cancelled
		}
		return baselineHTTPReceipt{}, false, errors.New("private baseline authorization failed")
	}
	if !submitted || requestErr != nil {
		if requestErr == nil {
			requestErr = errors.New("private baseline request was not authorized")
		}
		return baselineHTTPReceipt{}, false, requestErr
	}
	return receipt, found, nil
}
