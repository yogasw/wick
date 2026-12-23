package nodeclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"regexp"
)

const BaselineSetupLimit = 64 << 10

var setupDigest = regexp.MustCompile("^[0-9a-f]{64}$")
var errBaselineSetup = errors.New("current signed baseline setup unavailable")

// BaselineSetup is the exact public signed policy pair, not key material.
type BaselineSetup struct {
	EnvelopeSHA256 string `json:"envelopeSHA256"`
	Workspace      string `json:"workspace"`
	ActorNode      string `json:"actor_node"`
	Trust          string `json:"trust"`
	Policy         string `json:"policy"`
	OwnerPublicDER []byte `json:"owner_public_der"`
}
type baselineSetupIntent struct {
	Action         string `json:"action"`
	Workspace      string `json:"workspace"`
	ActorNode      string `json:"actor_node"`
	EnvelopeSHA256 string `json:"envelopeSHA256"`
}

// ReadBaselineSetup uses the enrolled origin and a new exact proof sequence.
// The native caller independently verifies the trust and policy signatures.
func (s *Session) ReadBaselineSetup(ctx context.Context, digest string) (result BaselineSetup, err error) {
	bad := errBaselineSetup
	if s == nil || s.client == nil || s.client.device == nil || s.client.device.fingerprint != s.fingerprint || !validToken(s.token) || !setupDigest.MatchString(digest) {
		return result, bad
	}
	i := baselineSetupIntent{"read_baseline_setup", s.client.workspace, s.nodeID, digest}
	ctx, cancel := context.WithTimeout(ctx, requestLimit)
	defer cancel()
	err = s.withNodeSequence(ctx, func(sequence uint64) error {
		body, e := json.Marshal(i)
		if e != nil || len(body) > 1536 {
			return bad
		}
		input := deviceProofInput(i.Workspace, i.ActorNode, syncProofPath, s.token, sequence, body)
		proof, e := s.client.device.signDeviceInput(input)
		clear(input)
		if e != nil {
			return bad
		}
		raw, e := json.Marshal(SyncAuthorization{s.nodeID, s.token, sequence, proof})
		if e != nil {
			return bad
		}
		defer clear(raw)
		req, e := http.NewRequestWithContext(ctx, http.MethodPost, s.client.origin+"/v1/backup-setup/read", nil)
		if e != nil {
			return bad
		}
		req.Header.Set("Wick-Chunk-Intent", base64.RawURLEncoding.EncodeToString(body))
		req.Header.Set("Wick-Chunk-Credential", base64.RawURLEncoding.EncodeToString(raw))
		req.Header.Set("Accept-Encoding", "identity")
		req.Header.Set("Accept", "application/json")
		resp, e := s.client.http.Do(req)
		if e != nil {
			return bad
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 || resp.Uncompressed || resp.Header.Get("Content-Encoding") != "" {
			return bad
		}
		typ, _, e := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		if e != nil || typ != "application/json" {
			return bad
		}
		data, e := io.ReadAll(io.LimitReader(resp.Body, BaselineSetupLimit+1))
		if e != nil || len(data) > BaselineSetupLimit {
			return bad
		}
		defer clear(data)
		var got BaselineSetup
		d := json.NewDecoder(bytes.NewReader(data))
		d.DisallowUnknownFields()
		if d.Decode(&got) != nil || d.Decode(new(any)) != io.EOF || got.EnvelopeSHA256 != digest || got.Workspace != i.Workspace || got.ActorNode != i.ActorNode || got.Trust == "" || got.Policy == "" || len(got.OwnerPublicDER) == 0 || len(got.OwnerPublicDER) > 512 {
			return bad
		}
		canonical, e := json.Marshal(got)
		if e != nil || !bytes.Equal(canonical, data) {
			return bad
		}
		result = got
		return nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return BaselineSetup{}, ctx.Err()
		}
		return BaselineSetup{}, bad
	}
	return result, nil
}
