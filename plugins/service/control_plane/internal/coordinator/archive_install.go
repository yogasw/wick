package coordinator

import (
	"context"
	"errors"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
)

// ArchiveInstallAuthorizer must independently grant offline installation, not
// merely reuse permission to publish or download the quarantined ciphertext.
type ArchiveInstallAuthorizer func(context.Context, Intent, string, string) error

// InstallQuarantined installs the verified current receiver archive into an
// authorized isolated destination, without activating a Wick instance.
func (a *Archive) InstallQuarantined(ctx context.Context, input RestoreInput, expectedSchema, destination string, authorize ArchiveInstallAuthorizer) error {
	if a == nil || authorize == nil || !validScope(input.Manifest.Scope) ||
		len(input.Key) != 32 || len(input.Signature) == 0 || len(input.Signature) > 80 || !validID(input.Policy.Receiver) {
		return snapshot.ErrOfflineRestoreDenied
	}
	ctx, cancel := context.WithTimeout(ctx, workLimit)
	defer cancel()
	input.Signature = append([]byte(nil), input.Signature...)
	m := input.Manifest
	tuple := archiveTuple{scope: m.Scope, receiver: input.Policy.Receiver}
	intent := Intent{Scope: m.Scope, Actor: tuple.receiver, Digest: m.Digest}
	check := func(ctx context.Context, req snapshot.OfflineRestoreRequest) error {
		if req.Scope != m.Scope || req.EnvelopeDigest != m.Digest || req.Destination != destination ||
			req.ExpectedSchema != expectedSchema || validateRestore(input) != nil ||
			authorize(ctx, intent, destination, expectedSchema) != nil {
			return snapshot.ErrOfflineRestoreDenied
		}
		cur, err := a.cursor(ctx, tuple)
		if err != nil || cur == nil || cur.Scope != m.Scope || cur.Digest != m.Digest {
			return snapshot.ErrOfflineRestoreDenied
		}
		return nil
	}
	req := snapshot.OfflineRestoreRequest{Scope: m.Scope, EnvelopeDigest: m.Digest, ExpectedSchema: expectedSchema, Destination: destination, Scratch: input.Scratch}
	if err := check(ctx, req); err != nil {
		return err
	}
	args := append(tuple.args(), m.Scope.Generation, m.Scope.KeyVersion, m.Digest, maxWireSize)
	var ciphertext []byte
	err := a.db.QueryRowContext(ctx, `SELECT ciphertext FROM wick_cp_restore_archive
		WHERE workspace=? AND dataset=? AND source_node=? AND receiver=?
		AND generation=? AND key_version=? AND digest=? AND length(ciphertext)<=?`, args...).Scan(&ciphertext)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return snapshot.ErrOfflineRestoreDenied
	}
	defer clear(ciphertext)
	return snapshot.InstallOfflineSnapshot(ctx, input.Key, ciphertext, req, check)
}
