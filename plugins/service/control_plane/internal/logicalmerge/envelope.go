package logicalmerge

import (
	"context"
	"crypto/hpke"
	"github.com/yogasw/wick/pkg/replica"
)

var ErrEnvelope = replica.ErrEnvelope

type Recipient = replica.Recipient
type RecipientPublic = replica.RecipientPublic
type RecipientEnvelope = replica.RecipientEnvelope
type ProtectedMetadata = replica.ProtectedMetadata
type AuthorizeEnvelope = replica.AuthorizeEnvelope

func fingerprint(b []byte) string { return replica.Fingerprint(b) }
func SealMetadataRevision(ctx context.Context, draft Revision, m Metadata, recipients []RecipientPublic, authorize AuthorizeEnvelope) (ProtectedMetadata, error) {
	return replica.SealMetadataRevision(ctx, draft, m, recipients, authorize)
}
func OpenMetadataRevision(ctx context.Context, event Event, blob []byte, envelope RecipientEnvelope, expected Recipient, private hpke.PrivateKey, authorize AuthorizeEnvelope) (Metadata, error) {
	return replica.OpenMetadataRevision(ctx, event, blob, envelope, expected, private, authorize)
}
