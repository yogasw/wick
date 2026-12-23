package nodeclient

import (
	"context"
	"encoding/json"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

// UseKeyEnvelopeAuthorization signs exact purpose, sender/recipient, key
// epoch, approved recovery fingerprint and ciphertext digest using the same
// persisted enrollment proof sequence. A retry always obtains a new proof.
func (s *Session) UseKeyEnvelopeAuthorization(ctx context.Context, i chunkwire.KeyEnvelopeIntent, submit func(context.Context, SyncAuthorization) error) error {
	if s == nil || s.client == nil || s.client.device == nil || s.client.device.fingerprint != s.fingerprint || !validToken(s.token) || submit == nil || !i.Valid() || i.Workspace != s.client.workspace || i.ActorNode != s.nodeID {
		return errDeviceProof
	}
	ctx, cancel := context.WithTimeout(ctx, requestLimit)
	defer cancel()
	return s.withNodeSequence(ctx, func(sequence uint64) error {
		body, err := json.Marshal(i)
		if err != nil {
			return errDeviceProof
		}
		input := deviceProofInput(i.Workspace, i.ActorNode, syncProofPath, s.token, sequence, body)
		proof, err := s.client.device.signDeviceInput(input)
		clear(input)
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return submit(ctx, SyncAuthorization{s.nodeID, s.token, sequence, proof})
	})
}

// NewSessionKeyEnvelopeTransport pins the enrolled HTTPS origin and its
// existing trusted TLS client. No URL from remote metadata can redirect a
// request or obtain an enrollment credential.
func NewSessionKeyEnvelopeTransport(session *Session) (*snapshotstream.HTTPKeyEnvelopeTransport, error) {
	if session == nil || session.client == nil || session.client.device == nil || session.client.device.fingerprint != session.fingerprint || !validToken(session.token) {
		return nil, errDeviceProof
	}
	return snapshotstream.NewHTTPKeyEnvelopeTransport(session.client.origin, session.client.http, func(ctx context.Context, i chunkwire.KeyEnvelopeIntent, submit func(context.Context, []byte) error) error {
		return session.UseKeyEnvelopeAuthorization(ctx, i, func(proofCtx context.Context, a SyncAuthorization) error {
			raw, err := json.Marshal(a)
			if err != nil {
				return err
			}
			defer clear(raw)
			return submit(proofCtx, raw)
		})
	})
}
