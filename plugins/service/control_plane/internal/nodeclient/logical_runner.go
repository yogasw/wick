package nodeclient

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/hpke"
	"errors"
	"sync"

	"github.com/yogasw/wick/pkg/replica"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/logicalmerge"
)

// LogicalRunner is a native bounded delivery/replay loop. It consumes a
// previously authorized stable-record outbox and applies only to an independent
// detached ledger; it must never be pointed at the live Wick DB. Optional
// reviewed CoreApply binding applies only unconflicted, non-deleted heads
// through the independently authorized core boundary. No loop is enabled.
type LogicalRunner struct {
	Session           *Session
	Journal           *logicalmerge.LogicalJournal
	Ledger            *logicalmerge.DetachedLedger
	Graph             string
	AuthorityPin      *ecdsa.PublicKey
	Policy            LogicalRecipientPolicy
	Recovery          hpke.PrivateKey
	AuthorizeEnvelope logicalmerge.AuthorizeEnvelope
	CoreApply         func(context.Context, replica.ApplyRequest) (replica.ApplyResult, error)
	// RemoteApply drains detached history first, then fetches a fresh private
	// authority proof for the sole current head. Core progress is separate.
	RemoteApply  bool
	CorePrepare  func(context.Context, replica.LogicalDelivery) (replica.MappingAttestation, error)
	nextCoreHead int
	mu           sync.Mutex
}
type LogicalTick struct {
	Published  bool
	CaughtUp   bool
	Received   bool
	Cursor     uint64
	Heads      []logicalmerge.StagedHead
	CoreStatus string
}

func (r *LogicalRunner) Tick(ctx context.Context) (LogicalTick, error) {
	if r == nil || r.Session == nil || r.Session.client == nil || r.Journal == nil || r.Ledger == nil || r.AuthorityPin == nil || r.Policy == nil || r.Recovery == nil || r.AuthorizeEnvelope == nil || (r.RemoteApply && r.CoreApply == nil) {
		return LogicalTick{}, errLogicalSync
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var result LogicalTick
	pending, err := r.Journal.Pending(ctx)
	if err != nil {
		return result, err
	}
	if pending != nil {
		receipts, err := r.Session.PublishLogical(ctx, pending.Data, r.Graph, r.AuthorityPin)
		if err != nil {
			return result, err
		}
		if err = r.Journal.Acknowledge(ctx, *pending, receipts, r.AuthorityPin); err != nil {
			return result, err
		}
		result.Published = true
	}
	cursor, err := r.Journal.Cursor(ctx)
	if err != nil {
		return result, err
	}
	result.Cursor = cursor
	d, err := r.Session.PullLogical(ctx, cursor, r.Graph, r.AuthorityPin, r.Policy)
	if err != nil {
		return result, err
	}
	if d == nil && !r.RemoteApply {
		return result, nil
	}
	var grant logicalmerge.Recipient
	var content, wrapped []byte
	if d != nil {
		grant, err = r.Policy(ctx, *d)
		if err != nil {
			return result, err
		}
		content, wrapped, err = r.Session.DownloadLogical(ctx, *d, r.Graph, r.AuthorityPin, r.Policy)
		if err != nil {
			return result, err
		}
		if err = r.Journal.StageReceived(ctx, *d, grant, r.AuthorityPin, content, wrapped); err != nil {
			return result, err
		}
	}
	// Reconstruct exact prior receipts from the journal, independently authorize
	// each record and open only under the local recipient recovery private key.
	// Network calls must not be made from the detached ledger's SQL transaction;
	// policy adapters used here are local current grant lookups.
	load := func(e logicalmerge.Event) (logicalmerge.InboxArtifact, logicalmerge.Recipient, error) {
		a, err := r.Journal.Inbox(ctx, e.ID)
		if err != nil {
			return a, logicalmerge.Recipient{}, err
		}
		g, err := r.Policy(ctx, a.Delivery)
		if err != nil || logicalmerge.VerifyLogicalDelivery(a.Delivery, r.Graph, r.Session.client.workspace, g, r.AuthorityPin) != nil || a.Delivery.RevisionID != e.ID {
			return a, g, errLogicalSync
		}
		if err = r.AuthorizeEnvelope(ctx, e, g); err != nil {
			return a, g, err
		}
		return a, g, nil
	}
	verify := func(e logicalmerge.Event) bool { _, _, err := load(e); return err == nil }
	resolve := func(c context.Context, e logicalmerge.Event) (logicalmerge.ResolvedMetadata, error) {
		a, g, err := load(e)
		if err != nil {
			return logicalmerge.ResolvedMetadata{}, err
		}
		if replica.OpaqueLogicalKey(e.Revision.Key) {
			if !r.RemoteApply || r.CorePrepare == nil {
				return logicalmerge.ResolvedMetadata{}, errLogicalSync
			}
			return logicalmerge.ResolvedMetadata{Ciphertext: a.Content, Opaque: true}, nil
		}
		m, err := logicalmerge.OpenMetadataRevision(c, e, a.Content, logicalmerge.RecipientEnvelope{Grant: g, Wrapped: a.Envelope}, g, r.Recovery, r.AuthorizeEnvelope)
		if err != nil {
			return logicalmerge.ResolvedMetadata{}, err
		}
		return logicalmerge.ResolvedMetadata{Ciphertext: a.Content, Metadata: m}, nil
	}
	var incoming []logicalmerge.Event
	if d != nil {
		incoming = []logicalmerge.Event{{ID: d.RevisionID, Revision: d.Revision}}
	}
	heads, err := r.Ledger.Apply(ctx, incoming, verify, resolve)
	if err != nil {
		return result, err
	}
	// A detached conflict or tombstone is retained for explicit resolution;
	// never forward it as a core mutation. If a provisioned core apply fails,
	// leave the cursor unchanged so the exact delivery is durably retried.
	if d == nil {
		result.CaughtUp = true
		result.Heads = heads
		for i := 0; i < len(heads); i++ {
			idx := (r.nextCoreHead + i) % len(heads)
			head := heads[idx]
			if head.Conflict || head.Deleted {
				result.CoreStatus = "quarantined"
				continue
			}
			a, e := r.Journal.Inbox(ctx, head.RevisionID)
			if e != nil {
				return result, e
			}
			acked, e := r.Journal.CoreAcknowledged(ctx, a.Delivery)
			if e != nil {
				return result, e
			}
			if acked {
				continue
			}
			r.nextCoreHead = (idx + 1) % len(heads)
			var c, w []byte
			var permit []byte
			if r.CorePrepare != nil {
				attestation, err := r.CorePrepare(ctx, a.Delivery)
				if err != nil {
					return result, err
				}
				c, w, permit, e = r.Session.DownloadLogicalWithCommitment(ctx, a.Delivery, r.Graph, r.AuthorityPin, r.Policy, attestation)
			} else {
				// Explicit offline fixture only. Connected supervisor must
				// bind CorePrepare so Gate can verify the actual local signer.
				c, w, permit, e = r.Session.DownloadLogicalWithPermit(ctx, a.Delivery, r.Graph, r.AuthorityPin, r.Policy)
			}
			if e != nil {
				return result, e
			}
			if !bytes.Equal(c, a.Content) || !bytes.Equal(w, a.Envelope) {
				return result, errLogicalSync
			}
			// A conflict after detached catchup, missing trusted mapping, or
			// unavailable signer cannot block receipt of newer history. No
			// ack or live mutation until a fresh signed proof is available.
			if len(permit) == 0 {
				result.CoreStatus = "awaiting_authority"
				break
			}
			applied, e := r.CoreApply(ctx, replica.ApplyRequest{Delivery: a.Delivery, Content: c, Envelope: w, RemotePermit: permit})
			if e != nil {
				return result, e
			}
			if applied.RevisionID == head.RevisionID && applied.Status == "waiting" {
				result.CoreStatus = "awaiting_definition"
				break
			}
			if applied.RevisionID != head.RevisionID || (applied.Status != "applied" && applied.Status != "duplicate") {
				return result, errLogicalSync
			}
			if e = r.Journal.AcknowledgeCore(ctx, a.Delivery, applied.Status); e != nil {
				return result, e
			}
			result.CoreStatus = applied.Status
			break // bounded one core apply per tick
		}
		return result, nil
	}
	event := incoming[0]
	if r.CoreApply != nil && !r.RemoteApply {
		for _, head := range heads {
			if head.RevisionID != event.ID {
				continue
			}
			if head.Conflict || head.Deleted {
				result.CoreStatus = "quarantined"
				break
			}
			applied, e := r.CoreApply(ctx, replica.ApplyRequest{Delivery: *d, Content: content, Envelope: wrapped})
			if e != nil {
				return result, e
			}
			if applied.RevisionID != event.ID || (applied.Status != "applied" && applied.Status != "duplicate" && applied.Status != "quarantined") {
				return result, errLogicalSync
			}
			result.CoreStatus = applied.Status
			break
		}
	}
	if err = r.Journal.Advance(ctx, cursor, *d, grant, r.AuthorityPin, func(_ context.Context, e logicalmerge.Event) error {
		if e.ID != event.ID {
			return errors.New("wrong logical replay")
		}
		return nil
	}); err != nil {
		return result, err
	}
	if r.RemoteApply {
		result.CoreStatus = "staged"
	}
	result.Received = true
	result.Cursor = d.Cursor
	result.Heads = heads
	return result, nil
}

// SetRotation/Rotation preserve fair bounded attempts across service ticks
// that reopen protected node state to release the shared device lock.
func (r *LogicalRunner) SetRotation(n int) {
	if n >= 0 {
		r.nextCoreHead = n
	}
}
func (r *LogicalRunner) Rotation() int { return r.nextCoreHead }
