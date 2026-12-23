//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"io"
	"os"
	"path/filepath"
)

func readNativeBaselineSetup(ctx context.Context, o nodeOptions, dir *os.File, meta nodePinned, nodeID string, s *nodeclient.Session, out io.Writer) error {
	a, err := readBaselineRootAnchor(o)
	if err != nil || a.CustodyMode != baselineLocalMode || !a.LocalLossAccepted || a.Workspace != meta.Workspace || a.NodeID != nodeID || a.MachineOrigin != meta.Origin {
		return errProductionProvisioning
	}
	e, err := readPreparedBaselineEnvelope(o.state, meta.Workspace, nodeID)
	if err != nil {
		return err
	}
	defer clear(e.Ciphertext)
	got, err := s.ReadBaselineSetup(ctx, e.Intent.EnvelopeSHA256)
	if err != nil {
		return err
	}
	tr, p, _, _, _, err := verifyBaselineOwnerPair(o, a, got.OwnerPublicDER, []byte(got.Trust), []byte(got.Policy))
	if err != nil || !p.AllowBackup || !localCustodyApproved(p, tr) || p.Capture.Scope.KeyID != e.Intent.KeyID || p.Capture.KeyEpoch != e.Intent.KeyEpoch || p.RecoveryFingerprint != e.Intent.RecoveryFingerprint || p.EnvelopeSHA256 != e.Intent.EnvelopeSHA256 || tr.RecoveryPrivatePath != filepath.Join(a.LocalCustodyDir, localRecoveryPrivate) || exactProductionSource(p) != nil || verifyLocalCorePins(a) != nil {
		return errProductionProvisioning
	}
	raw, err := json.Marshal(localOwnerProposal{Trust: got.Trust, Policy: got.Policy, OwnerPublicDER: got.OwnerPublicDER})
	if err != nil {
		return errProductionProvisioning
	}
	defer clear(raw)
	name := "baseline-setup-" + provisioningHash(raw) + ".json"
	dest := filepath.Join(o.state, name)
	if existing, err := nodeRead(dest, productionBundleLimit); err == nil {
		if !bytes.Equal(raw, existing) {
			clear(existing)
			return errProductionProvisioning
		}
		clear(existing)
	} else if err := nodePublish(dir, name, raw); err != nil {
		return errProductionProvisioning
	}
	_, err = fmt.Fprintln(out, dest)
	return err
}
