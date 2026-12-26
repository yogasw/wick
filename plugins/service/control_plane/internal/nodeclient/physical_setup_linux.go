//go:build linux && !android

package nodeclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net/http"
)

type PhysicalSetup struct {
	Workspace      string `json:"workspace"`
	ActorNode      string `json:"actor_node"`
	ProposalSHA256 string `json:"proposalSHA256"`
	Provisioning   string `json:"provisioning"`
}

// PhysicalSetupStatus reports only the exact owner-reviewed proposal state.
type PhysicalSetupStatus struct {
	Status         string `json:"status"`
	ProposalSHA256 string `json:"proposalSHA256"`
}
type physicalSetupIntent struct {
	Action         string `json:"action"`
	Workspace      string `json:"workspace"`
	ActorNode      string `json:"actor_node"`
	ProposalSHA256 string `json:"proposalSHA256"`
}

const physicalOwnerProposalDomain = "wick/physical-owner-proposal/v1\x00"

func PhysicalProposalSHA256(proposal []byte) string {
	sum := sha256.New()
	sum.Write([]byte(physicalOwnerProposalDomain))
	sum.Write(proposal)
	return hex.EncodeToString(sum.Sum(nil))
}

// ProposePhysicalSetup publishes only canonical public owner-review metadata
// from this enrolled device. It never grants policy or key access.
func (s *Session) ProposePhysicalSetup(ctx context.Context, proposal []byte) (PhysicalSetupStatus, error) {
	var result PhysicalSetupStatus
	if len(proposal) == 0 || len(proposal) > BaselineSetupLimit || !json.Valid(proposal) {
		return result, errPhysicalTransport
	}
	digest := PhysicalProposalSHA256(proposal)
	if err := s.physicalSetupRequest(ctx, "propose_physical_setup", digest, proposal, &result); err != nil {
		return PhysicalSetupStatus{}, err
	}
	if result.ProposalSHA256 != digest || (result.Status != "awaiting-owner" && result.Status != "prepared" && result.Status != "approved") {
		return PhysicalSetupStatus{}, errPhysicalTransport
	}
	return result, nil
}

// ReadPhysicalSetup retrieves only the exact previously approved public
// signed provisioning package for this enrolled device. Never a raw key.
func (s *Session) ReadPhysicalSetup(ctx context.Context, digest string) (result PhysicalSetup, err error) {
	err = s.physicalSetupRequest(ctx, "read_physical_setup", digest, nil, &result)
	if err != nil {
		return PhysicalSetup{}, err
	}
	if result.Workspace != s.client.workspace || result.ActorNode != s.nodeID || result.ProposalSHA256 != digest || len(result.Provisioning) == 0 || len(result.Provisioning) > BaselineSetupLimit {
		return PhysicalSetup{}, errPhysicalTransport
	}
	return result, nil
}
func (s *Session) physicalSetupRequest(ctx context.Context, action, digest string, payload []byte, out any) error {
	if s == nil || s.client == nil || s.client.device == nil || s.client.device.fingerprint != s.fingerprint || !validToken(s.token) || !setupDigest.MatchString(digest) {
		return errPhysicalTransport
	}
	i := physicalSetupIntent{action, s.client.workspace, s.nodeID, digest}
	ctx, cancel := context.WithTimeout(ctx, requestLimit)
	defer cancel()
	err := s.withNodeSequence(ctx, func(sequence uint64) error {
		body, e := json.Marshal(i)
		if e != nil {
			return errPhysicalTransport
		}
		input := deviceProofInput(i.Workspace, i.ActorNode, syncProofPath, s.token, sequence, body)
		proof, e := s.client.device.signDeviceInput(input)
		clear(input)
		if e != nil {
			return errPhysicalTransport
		}
		raw, e := json.Marshal(SyncAuthorization{s.nodeID, s.token, sequence, proof})
		if e != nil {
			return errPhysicalTransport
		}
		defer clear(raw)
		req, e := http.NewRequestWithContext(ctx, http.MethodPost, s.client.origin+"/v1/backup-setup/read", bytes.NewReader(payload))
		if e != nil {
			return errPhysicalTransport
		}
		if len(payload) > 0 {
			req.ContentLength = int64(len(payload))
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Wick-Chunk-Intent", base64.RawURLEncoding.EncodeToString(body))
		req.Header.Set("Wick-Chunk-Credential", base64.RawURLEncoding.EncodeToString(raw))
		req.Header.Set("Accept-Encoding", "identity")
		req.Header.Set("Accept", "application/json")
		response, e := s.client.http.Do(req)
		if e != nil {
			return errPhysicalTransport
		}
		defer response.Body.Close()
		if response.StatusCode != 200 || response.Uncompressed || response.Header.Get("Content-Encoding") != "" {
			return errPhysicalTransport
		}
		typ, _, e := mime.ParseMediaType(response.Header.Get("Content-Type"))
		if e != nil || typ != "application/json" {
			return errPhysicalTransport
		}
		data, e := io.ReadAll(io.LimitReader(response.Body, BaselineSetupLimit+1))
		if e != nil || len(data) > BaselineSetupLimit {
			return errPhysicalTransport
		}
		defer clear(data)
		if json.Unmarshal(data, out) != nil {
			return errPhysicalTransport
		}
		canonical, e := json.Marshal(out)
		if e != nil || !bytes.Equal(canonical, data) {
			return errPhysicalTransport
		}
		return nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errPhysicalTransport
	}
	return nil
}
