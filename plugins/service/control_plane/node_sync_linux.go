//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitedelta"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/syncrunner"
)

const nodeSyncPolicyFile = "sync-policy.json"
const nodeSyncPolicyVersion = "wick-control-plane-local-sync-policy-v1"
const nodeSyncPolicyDomain = "wick/control-plane-local-sync-policy/v1\x00"

var recoveryFingerprint = regexp.MustCompile(`^[a-f0-9]{64}$`)
var syncReference = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
var errSyncBindings = errors.New("native sync unavailable: trusted owner policy, core writer fence, key wrapping and private delta transport are not integrated")
var errSyncPolicy = errors.New("native sync unavailable: signed dataset policy absent, stale or invalid")

// nodeSyncPolicy contains references only. A local file or operator selection
// alone is not permission: an independently pinned owner authority signs
// these exact canonical bytes; VerifyCurrent must independently check current
// revision, recipient, selected scope and revocation on every run.
type nodeSyncPolicy struct {
	Format    string              `json:"format"`
	Workspace string              `json:"workspace"`
	NodeID    string              `json:"node_id"`
	Revision  string              `json:"revision"`
	IssuedAt  int64               `json:"issued_at"`
	ExpiresAt int64               `json:"expires_at"`
	Streams   []nodeSyncSelection `json:"streams"`
}
type nodeSyncSelection struct {
	SourcePath          string            `json:"source_path"`
	Scope               sqlitedelta.Scope `json:"scope"`
	WrappedKeyRef       string            `json:"wrapped_key_ref"`
	ReceiverKeyRef      string            `json:"receiver_key_ref"`
	RecoveryFingerprint string            `json:"recovery_fingerprint"`
	DeltaKeyID          string            `json:"delta_key_id"`
	ReceiverFingerprint string            `json:"receiver_fingerprint"`
	TransportEndpoint   string            `json:"transport_endpoint"`
}
type signedNodeSyncPolicy struct {
	Policy    json.RawMessage `json:"policy"`
	Signature []byte          `json:"signature"`
}

// nodeSyncBindings must be supplied by reviewed in-process integration, not
// from command line flags, environment variables, a Gate response or JSON.
// The default CLI has no bindings until production trust/fencing/transport
// implementations exist. Callbacks receive the protected resumed session,
// never a bearer or the local enrollment credential.
type nodeSyncBindings struct {
	PolicyAuthority    func(context.Context, *nodeclient.Session) (*ecdsa.PublicKey, error)
	VerifyCurrent      func(context.Context, *nodeclient.Session, nodeSyncPolicy) error
	OpenVerifiedSource func(context.Context, nodeSyncSelection) (*sql.DB, error)
	UnwrapDeltaKey     func(context.Context, *nodeclient.Session, nodeSyncSelection) (unwrappedNodeDeltaKey, error)
	ReceiverKey        func(context.Context, *nodeclient.Session, nodeSyncSelection) (*ecdsa.PublicKey, error)
	VerifyFence        func(context.Context, *nodeclient.Session, nodeSyncSelection) error
	VerifyTransport    func(context.Context, *nodeclient.Session, nodeSyncSelection) error
	Send               func(context.Context, *nodeclient.Session, nodeSyncSelection, sqlitedelta.EncryptedDelta) (sqlitedelta.DeltaAcknowledgement, error)
}

// unwrappedNodeDeltaKey attests the exact owner-authorized scope and
// recovery public key identity checked by the trusted wrapping adapter.
// The plaintext material is ephemeral and must never be logged or persisted.
type unwrappedNodeDeltaKey struct {
	Material                                       []byte
	Scope                                          sqlitedelta.Scope
	WrappedKeyRef, DeltaKeyID, RecoveryFingerprint string
}

func (b *nodeSyncBindings) complete() bool {
	return b != nil && b.PolicyAuthority != nil && b.VerifyCurrent != nil && b.OpenVerifiedSource != nil && b.UnwrapDeltaKey != nil && b.ReceiverKey != nil && b.VerifyFence != nil && b.VerifyTransport != nil && b.Send != nil
}
func cloneNodeSyncSelection(s nodeSyncSelection) nodeSyncSelection {
	s.Scope.Columns = slices.Clone(s.Scope.Columns)
	return s
}
func cloneNodeSyncPolicy(p nodeSyncPolicy) nodeSyncPolicy {
	p.Streams = slices.Clone(p.Streams)
	for i := range p.Streams {
		p.Streams[i] = cloneNodeSyncSelection(p.Streams[i])
	}
	return p
}
func readNodeSyncPolicy(ctx context.Context, state, workspace, nodeID string, session *nodeclient.Session, b *nodeSyncBindings) (nodeSyncPolicy, error) {
	bad := nodeSyncPolicy{}
	raw, err := nodeRead(filepath.Join(state, nodeSyncPolicyFile), 64<<10)
	if err != nil {
		return bad, errSyncPolicy
	}
	defer clear(raw)
	var envelope signedNodeSyncPolicy
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&envelope) != nil || d.Decode(new(any)) != io.EOF || len(envelope.Signature) == 0 || len(envelope.Signature) > 80 {
		return bad, errSyncPolicy
	}
	var p nodeSyncPolicy
	d = json.NewDecoder(bytes.NewReader(envelope.Policy))
	d.DisallowUnknownFields()
	if d.Decode(&p) != nil || d.Decode(new(any)) != io.EOF {
		return bad, errSyncPolicy
	}
	canonical, err := json.Marshal(p)
	if err != nil || !bytes.Equal(envelope.Policy, canonical) || p.Format != nodeSyncPolicyVersion || p.Workspace != workspace || p.NodeID != nodeID || !syncReference.MatchString(p.Revision) || !p.validTime() || len(p.Streams) == 0 || len(p.Streams) > syncrunner.MaxSelectedStreams {
		return bad, errSyncPolicy
	}
	key, err := b.PolicyAuthority(ctx, session)
	if err != nil || key == nil || key.Curve != elliptic.P256() || key.X == nil || key.Y == nil || !elliptic.P256().IsOnCurve(key.X, key.Y) {
		return bad, errSyncPolicy
	}
	digest := sha256.Sum256(append([]byte(nodeSyncPolicyDomain), canonical...))
	if !ecdsa.VerifyASN1(key, digest[:], envelope.Signature) {
		return bad, errSyncPolicy
	}
	// Reject any path inside private enrollment/counter state, even if signed.
	seen := map[string]bool{}
	for _, s := range p.Streams {
		u, err := url.Parse(s.TransportEndpoint)
		rel, relErr := filepath.Rel(state, s.SourcePath)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" || u.Opaque != "" || u.Path == "" || u.Path == "/" || path.Clean(u.Path) != u.Path ||
			relErr != nil || !(rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))) || !canonicalNodePath(s.SourcePath) ||
			s.Scope.Workspace != workspace || s.Scope.Source != nodeID || sqlitedelta.ValidateScope(s.Scope) != nil || seen[s.Scope.Stream] ||
			!syncReference.MatchString(s.WrappedKeyRef) || !syncReference.MatchString(s.ReceiverKeyRef) || !validReceiverFingerprint(s.ReceiverFingerprint) || !recoveryFingerprint.MatchString(s.RecoveryFingerprint) || !syncReference.MatchString(s.DeltaKeyID) {
			return bad, errSyncPolicy
		}
		seen[s.Scope.Stream] = true
	}
	if err := b.VerifyCurrent(ctx, session, cloneNodeSyncPolicy(p)); err != nil {
		return bad, errSyncPolicy
	}
	return p, nil
}
func (p nodeSyncPolicy) validTime() bool {
	now := time.Now().Unix()
	return p.IssuedAt > 0 && p.IssuedAt <= now && p.ExpiresAt > now && p.ExpiresAt-p.IssuedAt <= 24*60*60
}

// runSyncNode only runs after an existing protected enrollment and exclusive
// local device lock were obtained in runNodeWithSyncBindings. No policy,
// outbox/spool migration, source DB or key is created automatically.
func runSyncNode(ctx context.Context, op string, o nodeOptions, workspace, nodeID string, session *nodeclient.Session, stateDB *sql.DB, out io.Writer, b *nodeSyncBindings) error {
	if !b.complete() {
		return errSyncBindings
	}
	p, err := readNodeSyncPolicy(ctx, o.state, workspace, nodeID, session, b)
	if err != nil {
		return err
	}
	var journal *nodeclient.SyncJournal
	if op == "sync-status" {
		journal, err = nodeclient.ExistingSyncJournal(ctx, stateDB, workspace, nodeID)
	} else {
		journal, err = nodeclient.NewSyncJournal(ctx, stateDB, workspace, nodeID)
	}
	if err != nil || !session.MatchesSyncScope(workspace, nodeID, o.version, journal) {
		return errors.New("native sync unavailable: persistent journal or enrolled scope invalid")
	}
	var streams []syncrunner.Stream
	var opened []*sql.DB
	defer func() {
		for _, db := range opened {
			_ = db.Close()
		}
	}()
	current := func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !p.validTime() || b.VerifyCurrent(ctx, session, cloneNodeSyncPolicy(p)) != nil {
			return errSyncPolicy
		}
		return nil
	}
	for _, selected := range p.Streams {
		selection := cloneNodeSyncSelection(selected)
		if err := current(ctx); err != nil {
			return err
		}
		// Fence is checked before opening the selected source or unwrapping key;
		// it must independently verify native writer coverage and baseline receipt.
		if b.VerifyFence(ctx, session, cloneNodeSyncSelection(selection)) != nil {
			return errors.New("native sync unavailable: verified source fence or baseline missing")
		}
		if b.VerifyTransport(ctx, session, cloneNodeSyncSelection(selection)) != nil {
			return errors.New("native sync unavailable: private transport not verified")
		}
		recipient, err := b.ReceiverKey(ctx, session, cloneNodeSyncSelection(selection))
		if err != nil || recipient == nil {
			return errors.New("native sync unavailable: trusted receiver key missing")
		}
		fp, err := nodeclient.Fingerprint(recipient)
		if err != nil || fp != selection.ReceiverFingerprint {
			return errors.New("native sync unavailable: signed receiver fingerprint mismatch")
		}
		db, err := b.OpenVerifiedSource(ctx, cloneNodeSyncSelection(selection))
		if err != nil || db == nil {
			if db != nil {
				_ = db.Close()
			}
			return errors.New("native sync unavailable: selected source cannot be verified")
		}
		opened = append(opened, db)
		if err := verifyOpenedSource(ctx, db, selection.SourcePath); err != nil {
			return errors.New("native sync unavailable: selected source path mismatch")
		}
		key, err := b.UnwrapDeltaKey(ctx, session, cloneNodeSyncSelection(selection))
		if err != nil || len(key.Material) != 32 || !sqlitedelta.EqualScope(key.Scope, selection.Scope) || key.WrappedKeyRef != selection.WrappedKeyRef || key.DeltaKeyID != selection.DeltaKeyID || key.RecoveryFingerprint != selection.RecoveryFingerprint {
			clear(key.Material)
			return errors.New("native sync unavailable: wrapped delta key cannot be resolved")
		}
		codec, err := sqlitedelta.NewDeltaCodec(key.Material)
		clear(key.Material)
		if err != nil {
			return errors.New("native sync unavailable: invalid wrapped delta key")
		}

		streams = append(streams, syncrunner.Stream{Database: db, Scope: selection.Scope, Codec: codec, Receiver: recipient,
			Authorize: func(ctx context.Context, actual sqlitedelta.Scope) error {
				if !sqlitedelta.EqualScope(actual, selection.Scope) {
					return errSyncPolicy
				}
				return current(ctx)
			},
			VerifyFence: func(ctx context.Context, _ sqlitedelta.Scope) error {
				return b.VerifyFence(ctx, session, cloneNodeSyncSelection(selection))
			},
			VerifyTransport: func(ctx context.Context, _ sqlitedelta.Scope) error {
				return b.VerifyTransport(ctx, session, cloneNodeSyncSelection(selection))
			},
			Transport: func(ctx context.Context, d sqlitedelta.EncryptedDelta) (sqlitedelta.DeltaAcknowledgement, error) {
				if !sqlitedelta.EqualScope(d.Manifest.Scope, selection.Scope) {
					return sqlitedelta.DeltaAcknowledgement{}, errSyncPolicy
				}
				if err := current(ctx); err != nil {
					return sqlitedelta.DeltaAcknowledgement{}, err
				}
				return b.Send(ctx, session, cloneNodeSyncSelection(selection), d)
			},
		})
	}
	runner, err := syncrunner.New(streams)
	if err != nil || !runner.Ready(ctx) {
		return errors.New("native sync unavailable: source baseline, cursor, spool or transport unverified")
	}
	if op == "sync-status" {
		_, err := fmt.Fprintln(out, "Native incremental sync preflight verified; no upload requested.")
		return err
	}
	supervisor := &syncrunner.Supervisor{Session: session, Journal: journal, Runner: runner, Version: o.version}
	if o.interval == 0 {
		err = supervisor.Tick(ctx)
	} else {
		err = supervisor.Serve(ctx, o.interval)
	}
	if ctx.Err() != nil {
		return nil
	}
	if err != nil {
		return errors.New("native incremental sync cycle failed; pending data retained for authorized retry")
	}
	_, err = fmt.Fprintln(out, "Native incremental sync cycle verified.")
	return err
}

func validReceiverFingerprint(value string) bool {
	b, err := base64.RawURLEncoding.DecodeString(value)
	return err == nil && len(b) == 32 && base64.RawURLEncoding.EncodeToString(b) == value
}
func verifyOpenedSource(ctx context.Context, db *sql.DB, want string) error {
	var actual string
	if err := db.QueryRowContext(ctx, "SELECT file FROM pragma_database_list WHERE name='main'").Scan(&actual); err != nil || actual != want || !canonicalNodePath(actual) {
		return errSyncPolicy
	}
	info, err := os.Stat(actual)
	if err != nil || !info.Mode().IsRegular() {
		return errSyncPolicy
	}
	return nil
}
