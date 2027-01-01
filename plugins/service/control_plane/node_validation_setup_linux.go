//go:build linux && !android

package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hpke"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const sameNodeValidationDir = "same-node-validation"
const sameNodeValidationKeyFile = "validation-recovery-private.bin"

func readP256PublicDER(path, code string) ([]byte, error) {
	if !canonicalNodePath(path) {
		return nil, fmt.Errorf("%s: %s is not an existing canonical absolute path", code, path)
	}
	raw, e := nodeRead(path, 4096)
	if e != nil {
		return nil, fmt.Errorf("%s: %v", code, e)
	}
	v, e := x509.ParsePKIXPublicKey(raw)
	k, ok := v.(*ecdsa.PublicKey)
	if e != nil || !ok || k.Curve != elliptic.P256() {
		return nil, fmt.Errorf("%s: %s is not a P-256 PKIX public key (DER)", code, path)
	}
	return raw, nil
}

// validationSetup: control_plane validation-setup -join-pin P [-receipt-pin P] [-dry-run]
// Same-node validation on the SOURCE: a dedicated validation recovery key
// (distinct from the source local and workspace recovery keys, as the Security
// signer requires), the Join permit pins, and a validation-only trust file at
// its own path (validation-trust.json); the Join trust is never read or written.
func (c *rebaselineCLI) validationSetup(args []string) error {
	f := flag.NewFlagSet("validation-setup", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	joinPin := f.String("join-pin", "", "Join authority public DER (same file as the logical_join_source_public_pin setting)")
	receiptPin := f.String("receipt-pin", "", "receipt public DER (default: the source provisioning receipt key)")
	dry := f.Bool("dry-run", false, "print what would be written, write nothing")
	if f.Parse(args) != nil || f.NArg() != 0 || *joinPin == "" {
		return errors.New("usage: control_plane validation-setup -join-pin /path/join.der [-receipt-pin /path/receipt.der] [-dry-run]")
	}
	if !c.isRoot() {
		return errors.New("validation_setup_requires_root: the validation trust and key are root-owned; run as root")
	}
	if c.home == "" || !canonicalNodePath(c.home) {
		return errors.New("validation_setup_home_invalid: HOME must be a canonical absolute path (root's home)")
	}
	src, e := c.source()
	if e != nil {
		return e
	}
	a, _, e := c.readAnchor()
	if e != nil {
		return fmt.Errorf("validation_setup_anchor_unavailable: %v", e)
	}
	if a.Workspace != src.Workspace || a.SourceNode != src.Node || a.GraphID != src.Graph {
		return errors.New("validation_setup_anchor_scope_mismatch: rebaseline anchor workspace/sourceNode/graphId differ from the source provisioning")
	}
	if *receiptPin == "" {
		*receiptPin = src.ReceiptPublicPath
	}
	joinDER, e := readP256PublicDER(*joinPin, "validation_setup_join_pin_invalid")
	if e != nil {
		return e
	}
	receiptDER, e := readP256PublicDER(*receiptPin, "validation_setup_receipt_pin_invalid")
	if e != nil {
		return e
	}
	custody := filepath.Join(c.home, ".config", "wick-control-plane", sameNodeValidationDir)
	keyPath := filepath.Join(custody, sameNodeValidationKeyFile)
	trustPath := configuredValidationTrustFile(c.home)
	if trustPath == "" {
		return errors.New("validation_setup_trust_path_invalid: WICK_VALIDATION_TRUST_FILE must be a clean absolute path")
	}
	if trustPath == configuredReplicaTrustFile(c.home) {
		return fmt.Errorf("validation_setup_trust_path_conflict: %s is also the Join trust path (WICK_REPLICA_TRUST_FILE); point WICK_VALIDATION_TRUST_FILE at its own file", trustPath)
	}
	if c.state != "" && !nodePathsDisjoint(custody, c.state) {
		return errors.New("validation_setup_custody_path_invalid: validation custody overlaps the device state dir")
	}
	// Reuse an existing validation key (idempotent); otherwise a fresh one.
	var key hpke.PrivateKey
	newKey := false
	if raw, e := nodeRead(keyPath, 4096); e == nil {
		key, e = hpke.MLKEM768X25519().NewPrivateKey(raw)
		clear(raw)
		if e != nil {
			return fmt.Errorf("validation_setup_key_invalid: %s is not an ML-KEM-768+X25519 private key", keyPath)
		}
	} else if errors.Is(e, os.ErrNotExist) {
		if key, e = hpke.MLKEM768X25519().GenerateKey(); e != nil {
			return fmt.Errorf("validation_setup_keygen_failed: %v", e)
		}
		newKey = true
	} else {
		return fmt.Errorf("validation_setup_key_unreadable: %v", e)
	}
	pub := key.PublicKey().Bytes()
	fp := provisioningHash(pub)
	if fp == src.SourceRecoveryFingerprint {
		return errors.New("validation_setup_key_matches_source_recovery: the validation key must differ from the source local recovery key")
	}
	if fp == a.WorkspaceRecoveryFingerprint {
		return errors.New("validation_setup_key_matches_workspace_recovery: the validation key must differ from the workspace recovery key")
	}
	trust := r2JoinTrust{Workspace: src.Workspace, Graph: src.Graph, Node: src.Node, RecoveryFingerprint: fp, RecoveryPrivatePath: keyPath,
		PermitDirectory: custody, ReceiptPublicPath: filepath.Join(custody, "receipt.der"), SameNodeValidationOnly: true}
	trustRaw, e := json.Marshal(trust)
	if e != nil {
		return e
	}
	// Never replace a file that is not our own validation trust.
	if old, e := nodeRead(trustPath, 16384); e == nil {
		if !bytes.Equal(old, trustRaw) {
			var t r2JoinTrust
			if json.Unmarshal(old, &t) != nil || !t.SameNodeValidationOnly {
				return fmt.Errorf("validation_setup_trust_conflict: %s holds a file that is not a same-node validation trust; move it away (it is not the Join trust path), then rerun", trustPath)
			}
			return fmt.Errorf("validation_setup_trust_conflict: %s holds a different same-node validation trust (other key, scope or pins); remove it and %s to re-provision", trustPath, custody)
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return fmt.Errorf("validation_setup_trust_unreadable: %v", e)
	}
	public := base64.RawURLEncoding.EncodeToString(pub)
	if *dry {
		verb := "reuse"
		if newKey {
			verb = "generate"
		}
		fmt.Fprintf(c.out, "dry-run: would %s validation recovery key %s (root 0600)\n", verb, keyPath)
		fmt.Fprintf(c.out, "dry-run: would pin %s -> %s/join.der and %s -> %s/receipt.der (dir 0700)\n", *joinPin, custody, *receiptPin, custody)
		fmt.Fprintf(c.out, "dry-run: would write %s (0600):\n%s\n", trustPath, trustRaw)
		if newKey {
			fmt.Fprintln(c.out, "dry-run: the public value is printed on the real run (a dry-run key is discarded)")
		} else {
			fmt.Fprintf(c.out, "REBASELINE_SAME_NODE_RECOVERY_PUBLIC=%s\n", public)
		}
		return nil
	}
	dir, e := privatePairParent(c.home, custody)
	if e != nil {
		return fmt.Errorf("validation_setup_custody_unavailable: %v", e)
	}
	defer dir.Close()
	exactWrite := func(d *os.File, name string, raw []byte) error {
		path := filepath.Join(d.Name(), name)
		if old, e := nodeRead(path, int64(len(raw))+1); e == nil {
			if !bytes.Equal(old, raw) {
				return fmt.Errorf("validation_setup_pin_changed: %s differs from the requested pin; remove %s to re-provision", path, custody)
			}
			return nil
		} else if !errors.Is(e, os.ErrNotExist) {
			return fmt.Errorf("validation_setup_write_failed: %v", e)
		}
		if e := nodePublish(d, name, raw); e != nil {
			return fmt.Errorf("validation_setup_write_failed: %s: %v", path, e)
		}
		return nil
	}
	if newKey {
		private, e := key.Bytes()
		if e != nil {
			return fmt.Errorf("validation_setup_keygen_failed: %v", e)
		}
		e = nodePublish(dir, sameNodeValidationKeyFile, private)
		clear(private)
		if e != nil {
			return fmt.Errorf("validation_setup_write_failed: %s: %v", keyPath, e)
		}
	}
	if e = exactWrite(dir, "join.der", joinDER); e != nil {
		return e
	}
	if e = exactWrite(dir, "receipt.der", receiptDER); e != nil {
		return e
	}
	root, e := privatePairParent(c.home, filepath.Dir(trustPath))
	if e != nil {
		return fmt.Errorf("validation_setup_trust_path_invalid: %s must live under %s in private dirs: %v", trustPath, c.home, e)
	}
	defer root.Close()
	if e = exactWrite(root, filepath.Base(trustPath), trustRaw); e != nil {
		return e
	}
	// Read back through the same loader and key check the validator uses.
	t, _, e := readSameNodeValidationTrustAt(c.home)
	if e != nil || t.RecoveryFingerprint != fp {
		return fmt.Errorf("validation_setup_verify_failed: the validation trust loader rejects the written files (%v)", e)
	}
	if _, e = r2JoinRecovery(t); e != nil {
		return errors.New("validation_setup_verify_failed: the validation recovery key does not match the pinned fingerprint")
	}
	fmt.Fprintf(c.out, "Validation recovery key: %s (root 0600, on disk: the detached validator opens the staged recipient envelope with it; it only decrypts rebaseline validation copies)\n", keyPath)
	fmt.Fprintf(c.out, "Validation trust: %s (sameNodeValidationOnly=true, permit dir %s; Join trust %s untouched)\n", trustPath, custody, configuredReplicaTrustFile(c.home))
	fmt.Fprintf(c.out, "Validation recovery fingerprint: %s\n", fp)
	fmt.Fprintf(c.out, "Next: set on Gate the line below; REBASELINE_SAME_NODE_VALIDATION=true (Gate, Authority, Security); REBASELINE_SOURCE_NODE_ID=REBASELINE_VALIDATOR_NODE_ID=%s; restart the plugin. No Wick Admin step: the R2 restore runtime is on by default (join_r2_restore_runtime=false turns it off) and the scratch defaults to %s (0700, private tmpfs mounted on first use; join_r2_plain_scratch overrides).\n", src.Node, defaultR2ScratchPath(c.home))
	fmt.Fprintf(c.out, "REBASELINE_SAME_NODE_RECOVERY_PUBLIC=%s\n", public)
	return nil
}
