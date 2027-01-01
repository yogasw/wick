// Package coordinator composes the bounded local SQLite backup/restore
// primitives. It does not expose HTTP, configure R2, or activate a restored DB.
package coordinator

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"strings"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/syncplan"
)

const (
	maxWireSize = 33 << 20
	maxWireGen  = 1<<53 - 1
	workLimit   = 45 * time.Second
)

var (
	ErrInvalidBackup  = errors.New("invalid prepared snapshot or publication")
	ErrInvalidReceipt = errors.New("ciphertext receipt does not match the prepared snapshot")
	ErrUnavailable    = errors.New("control-plane dependency unavailable")
	ErrStale          = errors.New("snapshot archive checkpoint changed")
)

// Intent is sent to the trusted local adapter. The adapter derives grant
// permissions from registry and policy state, never from these fields alone.
type Intent struct {
	Scope      snapshot.Scope
	Actor      string
	Digest     string
	ByteLength int // PUT only; GET is bounded independently.
}

// Receipt is the metadata returned by the private R2 adapter. It is not
// sufficient to authorize publication on its own.
type Receipt struct {
	Digest string
	Size   int
}

// Publication is the proposed CAS update. A production adapter must check the
// live grant plus immutable storage receipt through private services and
// commit the CAS in a trusted coordinator, not trust caller metadata.
type Publication struct {
	Intent             Intent
	ExpectedGeneration uint64
	Receipt            Receipt
}

// BackupBackend must not disclose grant references outside the coordinating
// process. Commit must be idempotent for an already-published exact object.
type BackupBackend interface {
	GrantPut(context.Context, Intent) (string, error)
	Put(context.Context, string, string, []byte) (Receipt, error)
	Commit(context.Context, Publication) error
}

// RestoreBackend assumes the node's identity and policy come from verified
// coordinator state. StillAllowed must recheck live access before archive CAS.
type RestoreBackend interface {
	GrantGet(context.Context, Intent) (string, error)
	Get(context.Context, string, string, int) ([]byte, error) // enforce max length before allocating
	StillAllowed(context.Context, Intent) error
}

// Prepared retains only ciphertext, enabling exact digest-preserving retries
// after a lost receipt. Treat this value as single-owner, not concurrently mutable.
type Prepared struct {
	intent Intent
	body   []byte
}

func validScope(scope snapshot.Scope) bool {
	return scope.Dataset == "all" && validID(scope.Workspace) && validID(scope.SourceNode) &&
		scope.Generation > 0 && scope.Generation <= maxWireGen && scope.KeyVersion > 0
}

func validID(value string) bool {
	return len(value) > 0 && len(value) <= 128 && value != "." && value != ".." &&
		strings.IndexFunc(value, func(c rune) bool {
			return !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' ||
				c == '.' || c == '-' || c == '_')
		}) == -1
}

// Prepare captures and seals a full logical SQLite image. It makes no grant
// request and performs no network or application writes.
func Prepare(ctx context.Context, selection syncplan.Selection, options snapshot.CaptureOptions, key []byte, scope snapshot.Scope) (*Prepared, error) {
	if err := syncplan.RequireFullCapture(selection); err != nil {
		return nil, err
	}
	if !validScope(scope) {
		return nil, ErrInvalidBackup
	}
	body, err := snapshot.CaptureSealed(ctx, options, key, scope)
	if err != nil {
		return nil, err
	}
	if len(body) == 0 || len(body) > maxWireSize {
		clear(body)
		return nil, ErrInvalidBackup
	}
	return &Prepared{
		intent: Intent{Scope: scope, Actor: scope.SourceNode, Digest: snapshot.Digest(body), ByteLength: len(body)},
		body:   body,
	}, nil
}

// Release drops the caller's prepared ciphertext buffer.
func (p *Prepared) Release() {
	if p != nil {
		clear(p.body)
		p.body = nil
	}
}

// Publish uses trusted grant→immutable PUT→manifest CAS ordering. Failure
// does not delete any immutable object and the caller may retry the same p.
// This in-memory retry state does not survive process restart.
func Publish(ctx context.Context, backend BackupBackend, p *Prepared, expectedGeneration uint64) error {
	if backend == nil {
		return ErrUnavailable
	}
	if p == nil || !validScope(p.intent.Scope) || p.intent.Scope.Generation-1 != expectedGeneration ||
		len(p.body) == 0 || len(p.body) != p.intent.ByteLength || snapshot.Digest(p.body) != p.intent.Digest {
		return ErrInvalidBackup
	}
	ctx, cancel := context.WithTimeout(ctx, workLimit)
	defer cancel()
	ref, err := backend.GrantPut(ctx, p.intent)
	if err != nil || !validReference(ref) {
		return ErrUnavailable
	}
	// Do not allow a transport implementation to modify prepared retry bytes.
	copyBody := append([]byte(nil), p.body...)
	defer clear(copyBody)
	receipt, err := backend.Put(ctx, ref, p.intent.Digest, copyBody)
	if err != nil {
		return ErrUnavailable
	}
	if receipt.Digest != p.intent.Digest || receipt.Size != p.intent.ByteLength {
		return ErrInvalidReceipt
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := backend.Commit(ctx, Publication{Intent: p.intent, ExpectedGeneration: expectedGeneration, Receipt: receipt}); err != nil {
		return ErrUnavailable
	}
	return nil
}

func validReference(ref string) bool {
	if len(ref) != 43 || !strings.ContainsRune("AEIMQUYcgkosw048", rune(ref[42])) {
		return false
	}
	return strings.IndexFunc(ref, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-')
	}) == -1
}

// RestoreInput binds recipient trust, independently resolved key material,
// and a signed receiver grant. Scratch must be dedicated verified tmpfs.
type RestoreInput struct {
	Authority *ecdsa.PublicKey
	Policy    snapshot.ReceiverPolicy
	Key       []byte
	Manifest  snapshot.Manifest
	Signature []byte
	Scratch   string
}

// StageRestore checks the signed receiver grant before fetching, then
// decrypts and checks SQLite integrity, rechecks trust, and CAS-publishes
// ciphertext + cursor only to the isolated archive. No app DB is activated.
func StageRestore(ctx context.Context, backend RestoreBackend, archive *Archive, input RestoreInput) (snapshot.Cursor, error) {
	if backend == nil || archive == nil {
		return snapshot.Cursor{}, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, workLimit)
	defer cancel()
	m := input.Manifest
	if !validScope(m.Scope) || len(input.Key) != 32 || len(input.Signature) == 0 || len(input.Signature) > 80 ||
		!validID(input.Policy.Receiver) {
		return snapshot.Cursor{}, ErrInvalidBackup
	}
	sig := append([]byte(nil), input.Signature...)
	input.Signature = sig
	if err := validateRestore(input); err != nil {
		return snapshot.Cursor{}, err
	}
	tuple := archiveTuple{scope: m.Scope, receiver: input.Policy.Receiver}
	previous, err := archive.cursor(ctx, tuple)
	if err != nil {
		return snapshot.Cursor{}, err
	}
	intent := Intent{Scope: m.Scope, Actor: m.Receiver, Digest: m.Digest}
	if err := checkPrevious(previous, m.Scope); err != nil {
		return snapshot.Cursor{}, err
	}
	ref, err := backend.GrantGet(ctx, intent)
	if err != nil || !validReference(ref) {
		return snapshot.Cursor{}, ErrUnavailable
	}
	body, err := backend.Get(ctx, ref, m.Digest, maxWireSize)
	if err != nil || len(body) == 0 || len(body) > maxWireSize {
		return snapshot.Cursor{}, ErrUnavailable
	}
	// Transport relinquishes ownership of returned bytes. They are not persisted
	// until the independent AEAD, signature and SQLite checks have succeeded.
	defer clear(body)
	image, next, err := snapshot.StageApproved(time.Now(), input.Authority, input.Policy,
		input.Key, m, sig, previous, body)
	if err != nil {
		return snapshot.Cursor{}, err
	}
	defer clear(image)
	if err := snapshot.CheckStagedSQLite(ctx, input.Scratch, image); err != nil {
		return snapshot.Cursor{}, err
	}
	if err := backend.StillAllowed(ctx, intent); err != nil {
		return snapshot.Cursor{}, ErrUnavailable
	}
	if err := validateRestore(input); err != nil {
		return snapshot.Cursor{}, err
	}
	if err := archive.commit(ctx, tuple, previous, next, body); err != nil {
		return snapshot.Cursor{}, err
	}
	return next, nil
}

func validateRestore(input RestoreInput) error {
	return snapshot.ValidateApprovedManifest(time.Now(), input.Authority, input.Policy,
		input.Manifest, input.Signature)
}

func checkPrevious(previous *snapshot.Cursor, incoming snapshot.Scope) error {
	if previous != nil && (incoming.Generation <= previous.Scope.Generation ||
		incoming.KeyVersion < previous.Scope.KeyVersion) {
		return ErrStale
	}
	return nil
}
