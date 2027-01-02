//go:build linux && !android

package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/glebarez/go-sqlite"
	"github.com/yogasw/wick/internal/pqwrap"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"golang.org/x/sys/unix"
)

const (
	deviceFile   = "identity.json"
	sessionFile  = "enrollment.json"
	attemptFile  = "enrollment-attempt"
	sequenceFile = "heartbeat.sqlite"
)

type nodeOptions struct {
	backupDB, backupExclude, backupTarget, backupKey                        string
	backupForce, backupRestore, backupLatest                                bool
	backupIntent, backupStatusOnly                                          bool
	syncModes                                                               string
	syncPull                                                                bool
	syncWifiOnly, syncMetered                                               bool
	syncDailyCap                                                            int64
	state, credential, origin, workspace, version                           string
	interval                                                                time.Duration
	provisioningPackage                                                     string
	recoveryPublic, recoveryFingerprint, envelopeKeyID, approvedEnvelopeSHA string
	envelopeEpoch                                                           uint
	workspaceRecovery                                                       bool
	sourceRecoveryPrivate                                                   string
	kmsScope, kmsKeyID, kmsBundleSHA, kmsSessionPublic                      string
	kmsKeyEpoch                                                             uint
	kmsRegistrationFile                                                     string
	localCustodyDir, localCustodyProposal, localCustodyOutput               string
}

type nodePinned struct {
	Origin    string `json:"origin"`
	Workspace string `json:"workspace"`
	Platform  string `json:"platform"`
}

type protectedDevice struct {
	Pinned     nodePinned `json:"pinned"`
	Ciphertext []byte     `json:"ciphertext"`
}

type protectedEnrollment struct {
	NodeID   string `json:"node_id"`
	Envelope []byte `json:"envelope"`
}

type nodeKeyMaterial struct {
	device, session []byte
}

func (k nodeKeyMaterial) clear() {
	clear(k.device)
	clear(k.session)
}

func runNodeCLI(args []string) int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, unix.SIGTERM)
	defer cancel()
	reader := readPairingTerminal
	// A capability probe is intentionally side-effect free, even when the
	// host calls it before letting the operator enter a one-time token.
	if len(args) == 1 && args[0] == "pairing-capabilities" {
		if unsupportedPairingShell() {
			fmt.Fprintln(os.Stderr, "Native device pairing is not verified on Termux/Android.")
			return 2
		}
		fmt.Fprintln(os.Stdout, "wick-control-plane-pair-token-v1")
		return 0
	}
	if len(args) > 0 && args[0] == "pair-token" {
		if unsupportedPairingShell() {
			fmt.Fprintln(os.Stderr, "Native device pairing is not verified on Termux/Android.")
			return 2
		}
		if err := runGatePairingCLI(ctx, args[1:], os.Stdout, reader, nil); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}
	if err := runNodeWithNativeBindingsMode(ctx, args, os.Stdout, reader, nil, nil, true); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// A Linux-target binary can run in Termux; GOOS alone cannot establish
// support. The marker can only disable the handoff, never enable Android.
func unsupportedPairingShell() bool {
	return os.Getenv("TERMUX_VERSION") != "" || strings.Contains(os.Getenv("PREFIX"), "com.termux")
}

func runNode(ctx context.Context, args []string, out io.Writer, readTicket func() ([]byte, error), roots *x509.CertPool) error {
	return runNodeWithNativeBindings(ctx, args, out, readTicket, roots, nil)
}

func runNodeWithNativeBindings(ctx context.Context, args []string, out io.Writer, readTicket func() ([]byte, error), roots *x509.CertPool, baseline *nodeBaselineBindings) error {
	return runNodeWithNativeBindingsMode(ctx, args, out, readTicket, roots, baseline, false)
}
func runNodeWithNativeBindingsMode(ctx context.Context, args []string, out io.Writer, readTicket func() ([]byte, error), roots *x509.CertPool, baseline *nodeBaselineBindings, allowProduction bool) error {
	return runNodeObserved(ctx, args, out, readTicket, roots, baseline, allowProduction, nil)
}

func runNodeObserved(ctx context.Context, args []string, out io.Writer, readTicket func() ([]byte, error), roots *x509.CertPool, baseline *nodeBaselineBindings, allowProduction bool, observation *nodeclient.NativeRuntimeObservation) error {
	if len(args) == 0 {
		return errors.New("usage: control_plane node kms-register|kms-unlock|prepare|fingerprint|enroll|heartbeat|sync-status|sync-supervisor|prepare-physical-key|publish-physical-key|import-physical-policy|prepare-physical-policy|fetch-physical-policy|physical-sync-setup|physical-restore-check|fetch-baseline-setup|prepare-local-baseline-custody|attest-local-baseline-custody|provision-local-baseline-source|prepare-baseline-envelope|publish-baseline-envelope|import-baseline|backup-baseline|restore-baseline [options]")
	}
	op := args[0]
	var o nodeOptions
	f := flag.NewFlagSet(op, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.StringVar(&o.state, "state", "", "existing private persistent state directory")
	f.StringVar(&o.credential, "credential", "", "protected file containing a dedicated 32-byte credential")
	switch op {
	case "prepare":
		f.StringVar(&o.origin, "origin", "", "trusted HTTPS device origin")
		f.StringVar(&o.workspace, "workspace", "", "trusted workspace")
	case "fingerprint", "enroll", "backup-baseline", "restore-baseline", "fetch-baseline-setup":
	case "backup-v2":
		f.StringVar(&o.backupDB, "db", "", "absolute path of the live wick SQLite database (opened read-only)")
		f.StringVar(&o.backupExclude, "exclude", "", "comma separated tables or patterns to skip; empty = defaults")
		f.BoolVar(&o.backupForce, "force", false, "run now even when the database is unchanged")
		f.BoolVar(&o.backupIntent, "intent", false, "fetch one owner request from Gate (after a wake), run or check it, and report the result")
		f.BoolVar(&o.backupStatusOnly, "status-only", false, "with -intent: report the current status even for a run request (backup v2 off or no database)")
	case "changes-sync":
		f.StringVar(&o.backupDB, "db", "", "absolute path of the live wick SQLite database")
		f.StringVar(&o.backupExclude, "exclude", "", "backup v2 exclude list (tables skipped by sync too)")
		f.StringVar(&o.syncModes, "modes", "", "per-table modes: table=two-way|backup-only|skip, comma separated")
		f.BoolVar(&o.syncPull, "pull", true, "also pull and merge peer batches")
		f.BoolVar(&o.syncWifiOnly, "wifi-only", false, "pause uploads/downloads on a metered network")
		f.BoolVar(&o.syncMetered, "metered", false, "the host reports a metered network (best effort)")
		f.Int64Var(&o.syncDailyCap, "daily-byte-cap", twoWayDefaultDayCap, "bytes up+down per UTC day; 0 = unlimited")
	case "backup-v2-restore":
		o.backupRestore = true
		f.BoolVar(&o.backupLatest, "latest", false, "restore the latest verified backup of this device")
		f.StringVar(&o.backupKey, "key", "", "restore this object key instead of the latest")
		f.StringVar(&o.backupTarget, "target", "", "absolute path of the new DB file; must not exist")
	case "kms-register":
		f.StringVar(&o.kmsRegistrationFile, "registration-file", "", "owner-only encrypted registration package")
	case "kms-unlock":
		f.StringVar(&o.kmsScope, "scope", "", "core or secure_exchange")
		f.StringVar(&o.kmsKeyID, "key-id", "", "workspace KMS SHA-256")
		f.UintVar(&o.kmsKeyEpoch, "key-epoch", 0, "workspace KMS key epoch")
		f.StringVar(&o.kmsBundleSHA, "bundle-sha256", "", "approved ciphertext bundle SHA-256")
		f.StringVar(&o.kmsSessionPublic, "session-public", "", "ephemeral core public key (base64url; never private key)")
	case "prepare-local-baseline-custody":
		f.StringVar(&o.localCustodyDir, "custody-dir", "", "new protected local custody directory")
	case "provision-local-baseline-source":
		f.StringVar(&o.localCustodyProposal, "proposal", "", "protected owner-signed exact policy; core and other clients must be stopped")
	case "attest-local-baseline-custody":
		f.StringVar(&o.localCustodyProposal, "proposal", "", "protected owner-signed policy output")
		f.StringVar(&o.localCustodyOutput, "package-out", "", "new protected bundle output")
	case "prepare-physical-key":
		f.StringVar(&o.envelopeKeyID, "key-id", "", "exact dedicated physical delta key ID")
		f.UintVar(&o.envelopeEpoch, "key-epoch", 0, "exact delta key epoch")
	case "publish-physical-key":
		f.StringVar(&o.approvedEnvelopeSHA, "approved-envelope-sha256", "", "exact owner-approved physical delta envelope SHA-256")
	case "import-physical-policy":
		f.StringVar(&o.provisioningPackage, "package", "", "protected owner-signed exact physical provisioning")
	case "physical-sync-setup", "physical-restore-check", "prepare-physical-policy", "fetch-physical-policy", "rebaseline-ack-status":
	case "prepare-baseline-envelope":
		f.BoolVar(&o.workspaceRecovery, "workspace-recovery", false, "rewrap the existing snapshot keyset to approved workspace custodian")
		f.StringVar(&o.sourceRecoveryPrivate, "source-recovery-private", "", "protected existing source recovery private key file (read only for initial rewrap)")
		f.StringVar(&o.recoveryPublic, "recovery-public", "", "protected file containing independently approved hybrid recovery public bytes")
		f.StringVar(&o.recoveryFingerprint, "recovery-fingerprint", "", "independently verified SHA-256 fingerprint")
		f.StringVar(&o.envelopeKeyID, "key-id", "", "exact dedicated snapshot key ID")
		f.UintVar(&o.envelopeEpoch, "key-epoch", 0, "exact snapshot key epoch")
	case "publish-baseline-envelope":
		f.BoolVar(&o.workspaceRecovery, "workspace-recovery", false, "publish retained owner-approved workspace recovery envelope")
		f.StringVar(&o.approvedEnvelopeSHA, "approved-envelope-sha256", "", "exact owner-approved retained ciphertext SHA-256")
	case "import-baseline":
		f.StringVar(&o.provisioningPackage, "package", "", "existing protected owner- and custody-signed package")
	case "sync-status":
		f.StringVar(&o.version, "version", "", "actual Wick build version to report")
	case "heartbeat", "sync-supervisor":
		f.StringVar(&o.version, "version", "", "actual Wick build version to report")
		f.DurationVar(&o.interval, "interval", 0, "optional heartbeat interval (at least 30 seconds)")
	default:
		return errors.New("invalid device operation")
	}
	if err := f.Parse(args[1:]); err != nil || f.NArg() != 0 || o.interval < 0 ||
		o.interval > 0 && o.interval < 30*time.Second || (op == "heartbeat" || op == "sync-status" || op == "sync-supervisor") && strings.TrimSpace(o.version) == "" || op == "sync-supervisor" && o.interval > 2*time.Minute {
		return errors.New("invalid device options")
	}
	physicalRequested := false
	if op == "sync-status" || op == "sync-supervisor" {
		if !allowProduction || os.Geteuid() != 0 {
			return errSyncBindings
		}
		if _, err := os.Lstat(filepath.Join(o.state, physicalLocalFile)); err != nil {
			return errSyncBindings
		}
		physicalRequested = true
	}
	if (op == "prepare-physical-key" || op == "publish-physical-key" || op == "import-physical-policy" || op == "prepare-physical-policy" || op == "fetch-physical-policy" || op == "physical-sync-setup" || op == "physical-restore-check" || op == "rebaseline-ack-status") && (!allowProduction || os.Geteuid() != 0) {
		return errPhysicalProvision
	}
	if (op == "kms-register" || op == "kms-unlock" || op == "prepare-baseline-envelope" || op == "publish-baseline-envelope" || op == "prepare-local-baseline-custody" || op == "attest-local-baseline-custody" || op == "provision-local-baseline-source" || op == "fetch-baseline-setup") && (!allowProduction || os.Geteuid() != 0) {
		return errPreparedEnvelope
	}
	if op == "import-baseline" {
		if !allowProduction || os.Geteuid() != 0 || !canonicalNodePath(o.provisioningPackage) {
			return errProductionProvisioning
		}
		if _, err := readBaselineRootAnchor(o); err != nil {
			return err
		}
	}
	if (op == "backup-baseline" || op == "restore-baseline") && baseline == nil && allowProduction {
		var err error
		baseline, err = nodeCLIProductionBindings(o, op)
		if err != nil {
			return err
		}
	}
	if (op == "backup-baseline" || op == "restore-baseline") && !baseline.complete() {
		return errBaselineBindings
	}
	dir, lock, err := nodeState(o.state)
	if err != nil {
		return err
	}
	defer dir.Close()
	defer lock.Close()
	keys, err := nodeKeys(o.credential, o.state)
	if err != nil {
		return err
	}
	defer keys.clear()
	if op == "prepare" {
		return prepareNode(o, keys, dir, out, roots)
	}
	meta, device, err := loadNode(o.state, keys)
	if err != nil {
		return err
	}
	if op == "fingerprint" {
		return printNodeFingerprint(out, &device.PublicKey)
	}
	client, err := nodeclient.New(meta.Origin, meta.Workspace, roots, device)
	if err != nil {
		return errors.New("saved device configuration invalid")
	}
	if op == "enroll" {
		return enrollNode(ctx, o, meta, client, keys, dir, out, readTicket)
	}

	var enrolled protectedEnrollment
	if err := nodeReadJSON(filepath.Join(o.state, sessionFile), &enrolled); err != nil {
		return errors.New("no protected enrollment; check device state or revoke and re-enroll")
	}
	db, seq, err := nodeSequences(ctx, o.state, false)
	if err != nil {
		return err
	}
	defer db.Close()
	session, err := client.ResumeSession(keys.session, enrolled.Envelope, nodeclient.SessionIdentity{
		NodeID: enrolled.NodeID, Platform: meta.Platform, Device: &device.PublicKey,
	}, seq)
	if err != nil {
		return errors.New("protected enrollment unavailable; revoke and re-enroll if key material was lost")
	}
	if op == "changes-sync" {
		return runChangesSyncNode(ctx, o, meta.Workspace, enrolled.NodeID, session, out)
	}
	if op == "backup-v2" || op == "backup-v2-restore" {
		return runBackupV2Node(ctx, o, meta.Workspace, enrolled.NodeID, session, out)
	}
	if op == "kms-register" {
		var registration pqwrap.RegistrationPackage
		if !canonicalNodePath(o.kmsRegistrationFile) || nodeReadJSON(o.kmsRegistrationFile, &registration) != nil {
			return errors.New("invalid protected workspace registration package")
		}
		candidate, err := session.StageKMSRegistration(ctx, registration)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(candidate)
	}
	if op == "kms-unlock" {
		public, e := base64.RawURLEncoding.Strict().DecodeString(o.kmsSessionPublic)
		if e != nil || len(public) != 1216 || o.kmsKeyEpoch == 0 || uint64(o.kmsKeyEpoch) > uint64(^uint32(0)) {
			return errors.New("invalid workspace KMS request")
		}
		result, e := session.UnlockKMS(ctx, nodeclient.KMSUnlockSpec{Scope: o.kmsScope, KeyID: o.kmsKeyID, KeyEpoch: uint32(o.kmsKeyEpoch), Bundle: o.kmsBundleSHA, SessionPublic: public})
		if e != nil {
			return e
		}
		return json.NewEncoder(out).Encode(result)
	}
	if op == "fetch-baseline-setup" {
		return readNativeBaselineSetup(ctx, o, dir, meta, enrolled.NodeID, session, out)
	}
	if op == "prepare-local-baseline-custody" {
		return prepareLocalBaselineCustody(o, meta.Workspace, enrolled.NodeID, o.localCustodyDir, out)
	}
	if op == "provision-local-baseline-source" {
		return provisionLocalBaselineSource(o, meta, enrolled.NodeID, o.localCustodyProposal, out)
	}
	if op == "attest-local-baseline-custody" {
		return attestLocalBaselineCustody(ctx, o, meta, enrolled.NodeID, o.localCustodyProposal, o.localCustodyOutput, out)
	}
	if op == "prepare-baseline-envelope" {
		return prepareNativeBaselineEnvelope(o, dir, meta.Workspace, enrolled.NodeID, out)
	}
	if op == "publish-baseline-envelope" {
		return publishNativeBaselineEnvelope(ctx, o, meta.Workspace, enrolled.NodeID, session, out)
	}
	if op == "import-baseline" {
		if err := importBaselineProvisioning(o, dir, meta, enrolled.NodeID, o.provisioningPackage); err != nil {
			return err
		}
		_, err := fmt.Fprintln(out, "Signed native baseline provisioning installed. Setup verification still required before backup.")
		return err
	}
	if op == "prepare-physical-key" {
		return preparePhysicalKey(o, dir, meta.Workspace, enrolled.NodeID, out)
	}
	if op == "publish-physical-key" {
		return publishPhysicalKey(ctx, o, meta.Workspace, enrolled.NodeID, session, out)
	}
	if op == "import-physical-policy" {
		return importPhysicalProvision(o, dir, meta, enrolled.NodeID)
	}
	if op == "prepare-physical-policy" {
		return preparePhysicalPolicyCandidate(ctx, o, dir, meta, enrolled.NodeID, session, out)
	}
	if op == "rebaseline-ack-status" {
		return inspectExpiredRebaselineAck(ctx, o, dir, meta, enrolled.NodeID, session, out)
	}
	if op == "fetch-physical-policy" {
		return fetchPhysicalPolicy(ctx, o, dir, meta, enrolled.NodeID, session, out)
	}
	if op == "physical-sync-setup" || op == "physical-restore-check" || physicalRequested {
		return runPhysicalNode(ctx, op, o, dir, meta, enrolled.NodeID, session, db, out)
	}
	if op == "backup-baseline" || op == "restore-baseline" {
		return runBaselineNode(ctx, op, o, meta.Workspace, enrolled.NodeID, session, dir, out, baseline)
	}
	for {
		var node nodeclient.Node
		var err error
		if observation != nil {
			node, err = session.HeartbeatWithBuild(ctx, o.version, *observation, deviceBuild(o.version))
			if err == nil {
				noteDeviceVersion(o.state, o.version, node.Targets)
			}
		} else {
			node, err = session.Heartbeat(ctx, o.version)
		}
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return errors.New("heartbeat failed; verify device status before retrying")
		}
		if observation != nil {
			observation.RebaselineValidation = node.RebaselineValidation
			observation.SyncWake = node.SyncWake
		}
		if _, err = fmt.Fprintf(out, "Heartbeat verified for %s\n", node.ID); err != nil {
			return errors.New("cannot report heartbeat")
		}
		if o.interval == 0 {
			return nil
		}
		timer := time.NewTimer(o.interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

func canonicalNodePath(path string) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return false
	}
	actual, err := filepath.EvalSymlinks(path)
	return err == nil && actual == path
}

var errNodeStateBusy = errors.New("protected device operation in progress")

func openNodeStateDirectory(path string) (*os.File, error) {
	unavailable := errors.New("device state requires an existing, owned 0700 persistent directory with no symlinks")
	if !canonicalNodePath(path) {
		return nil, unavailable
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, unavailable
	}
	dir := os.NewFile(uintptr(fd), path)
	var st unix.Stat_t
	var fs unix.Statfs_t
	if unix.Fstat(fd, &st) != nil || st.Uid != uint32(os.Geteuid()) || st.Mode&0777 != 0700 ||
		unix.Fstatfs(fd, &fs) != nil || fs.Type == unix.TMPFS_MAGIC || fs.Type == unix.RAMFS_MAGIC {
		dir.Close()
		return nil, unavailable
	}
	return dir, nil
}

func nodeState(path string) (*os.File, *os.File, error) {
	dir, err := openNodeStateDirectory(path)
	if err != nil {
		return nil, nil, err
	}
	fd := int(dir.Fd())
	var st unix.Stat_t
	lfd, err := unix.Openat(fd, ".lock", unix.O_RDWR|unix.O_CREAT|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	if err != nil {
		dir.Close()
		return nil, nil, errors.New("device lock unavailable")
	}
	lock := os.NewFile(uintptr(lfd), ".lock")
	if unix.Fstat(lfd, &st) != nil || !nodePrivateFile(st) {
		lock.Close()
		dir.Close()
		return nil, nil, errors.New("device lock invalid")
	}
	if err := unix.Flock(lfd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lock.Close()
		dir.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, nil, errNodeStateBusy
		}
		return nil, nil, errors.New("device lock unavailable")
	}
	return dir, lock, nil
}

func nodePrivateFile(st unix.Stat_t) bool {
	return st.Mode&unix.S_IFMT == unix.S_IFREG && st.Uid == uint32(os.Geteuid()) &&
		st.Mode&0777&^0600 == 0 && st.Nlink == 1
}

func nodeRead(path string, limit int64) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || !nodePrivateFile(st) || st.Size > limit {
		return nil, errors.New("unprotected or oversized device file")
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(raw)) > limit {
		clear(raw)
		return nil, errors.New("cannot read protected device file")
	}
	return raw, nil
}

func nodeReadJSON(path string, target any) error {
	raw, err := nodeRead(path, 4096)
	if err != nil {
		return err
	}
	defer clear(raw)
	return json.Unmarshal(raw, target)
}

func nodeKeys(path, state string) (nodeKeyMaterial, error) {
	required := errors.New("provision an owned 32-byte credential file with no symlinks or group/world access outside device state")
	if !canonicalNodePath(path) || strings.HasPrefix(path, state+string(os.PathSeparator)) {
		return nodeKeyMaterial{}, required
	}
	raw, err := nodeRead(path, 32)
	defer clear(raw)
	if err != nil || len(raw) != 32 {
		return nodeKeyMaterial{}, required
	}
	id, err := hkdf.Key(sha256.New, raw, nil, "wick-control-plane:local-device-key:v1", 32)
	if err != nil {
		return nodeKeyMaterial{}, required
	}
	token, err := hkdf.Key(sha256.New, raw, nil, "wick-control-plane:local-session-key:v1", 32)
	if err != nil {
		clear(id)
		return nodeKeyMaterial{}, required
	}
	return nodeKeyMaterial{id, token}, nil
}

func deviceCipher(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(b)
}

func deviceAAD(m nodePinned) []byte {
	raw, _ := json.Marshal(m)
	return append([]byte("wick-control-plane:local-device-state:v1\x00"), raw...)
}

func prepareNode(o nodeOptions, keys nodeKeyMaterial, dir *os.File, out io.Writer, roots *x509.CertPool) error {
	// An absent identity alongside enrollment artifacts is damage, not a fresh
	// installation. Never mint a replacement under the old device state.
	for _, name := range []string{deviceFile, sessionFile, attemptFile, sequenceFile} {
		if _, err := os.Lstat(filepath.Join(o.state, name)); !errors.Is(err, os.ErrNotExist) {
			return errors.New("cannot create identity; existing device state requires recovery")
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return errors.New("cannot generate local device key")
	}
	meta := nodePinned{o.origin, o.workspace, "linux"}
	if _, err := nodeclient.New(meta.Origin, meta.Workspace, roots, key); err != nil {
		return errors.New("configure a trusted HTTPS device origin and workspace")
	}
	aead, err := deviceCipher(keys.device)
	if err != nil {
		return errors.New("cannot protect local device key")
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	defer clear(der)
	if err != nil {
		return errors.New("cannot encode local device key")
	}
	body, _ := json.Marshal(protectedDevice{meta, aead.Seal(nil, nil, der, deviceAAD(meta))})
	if err := nodePublish(dir, deviceFile, body); err != nil {
		return errors.New("cannot create identity; device state may already exist")
	}
	return printNodeFingerprint(out, &key.PublicKey)
}

func printNodeFingerprint(out io.Writer, key *ecdsa.PublicKey) error {
	fingerprint, err := nodeclient.Fingerprint(key)
	if err != nil {
		return errors.New("cannot derive device fingerprint")
	}
	if _, err = fmt.Fprintln(out, fingerprint); err != nil {
		return errors.New("cannot report public fingerprint")
	}
	return nil
}

func loadNode(path string, keys nodeKeyMaterial) (nodePinned, *ecdsa.PrivateKey, error) {
	unavailable := errors.New("cannot open protected device identity")
	var saved protectedDevice
	if nodeReadJSON(filepath.Join(path, deviceFile), &saved) != nil || saved.Pinned.Platform != "linux" {
		return nodePinned{}, nil, unavailable
	}
	aead, err := deviceCipher(keys.device)
	if err != nil {
		return nodePinned{}, nil, unavailable
	}
	der, err := aead.Open(nil, nil, saved.Ciphertext, deviceAAD(saved.Pinned))
	defer clear(der)
	if err != nil {
		return nodePinned{}, nil, unavailable
	}
	parsed, err := x509.ParsePKCS8PrivateKey(der)
	key, ok := parsed.(*ecdsa.PrivateKey)
	if err != nil || !ok || key.Curve != elliptic.P256() {
		return nodePinned{}, nil, unavailable
	}
	return saved.Pinned, key, nil
}

func nodePublish(dir *os.File, name string, contents []byte) error {
	f, err := os.CreateTemp(dir.Name(), ".pending-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, w := f.Write(contents)
	s := f.Sync()
	c := f.Close()
	if err := errors.Join(w, s, c); err != nil {
		return err
	}
	if err := os.Link(f.Name(), filepath.Join(dir.Name(), name)); err != nil {
		return err
	}
	if err := os.Remove(f.Name()); err != nil {
		return err
	}
	return dir.Sync()
}

func nodeSequences(ctx context.Context, path string, create bool) (*sql.DB, *nodeclient.SQLiteSequences, error) {
	name := filepath.Join(path, sequenceFile)
	bad := errors.New("persistent heartbeat counter unavailable; never recreate a lost counter for an existing enrollment")
	flag := unix.O_RDONLY
	if create {
		flag = unix.O_WRONLY | unix.O_CREAT | unix.O_EXCL
	}
	fd, err := unix.Open(name, flag|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	if err != nil {
		return nil, nil, bad
	}
	var st unix.Stat_t
	statErr := unix.Fstat(fd, &st)
	closeErr := unix.Close(fd)
	if statErr != nil || closeErr != nil || !nodePrivateFile(st) {
		return nil, nil, bad
	}
	u := url.URL{Scheme: "file", Path: name, RawQuery: "mode=rw&_pragma=synchronous(FULL)&_pragma=journal_mode(DELETE)&_pragma=trusted_schema(0)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, nil, bad
	}
	db.SetMaxOpenConns(1)
	if !create {
		var n int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM main.sqlite_schema WHERE name='wick_cp_node_sequence' AND type='table'").Scan(&n); err != nil || n != 1 {
			db.Close()
			return nil, nil, bad
		}
	}
	seq, err := nodeclient.NewSQLiteSequences(ctx, db)
	if err != nil {
		db.Close()
		return nil, nil, bad
	}
	return db, seq, nil
}

func enrollNode(ctx context.Context, o nodeOptions, meta nodePinned, client *nodeclient.Client, keys nodeKeyMaterial,
	dir *os.File, out io.Writer, readTicket func() ([]byte, error)) error {
	const recovery = "verify the owner registry and revoke the device if present before preparing fresh local state"
	if _, err := os.Lstat(filepath.Join(o.state, attemptFile)); !errors.Is(err, os.ErrNotExist) {
		return errors.New("enrollment was already attempted; " + recovery)
	}
	if _, err := os.Lstat(filepath.Join(o.state, sessionFile)); !errors.Is(err, os.ErrNotExist) {
		return errors.New("an enrollment already exists; " + recovery)
	}
	ticket, err := readTicket()
	defer clear(ticket)
	decoded, decodeErr := base64.RawURLEncoding.Strict().DecodeString(string(ticket))
	defer clear(decoded)
	if err != nil || decodeErr != nil || len(ticket) != 43 || len(decoded) != 32 {
		return errors.New("a valid one-time ticket is required")
	}
	if err := nodePublish(dir, attemptFile, []byte("attempted\n")); err != nil {
		return errors.New("cannot record enrollment attempt; " + recovery)
	}
	db, seq, err := nodeSequences(ctx, o.state, true)
	if err != nil {
		return err
	}
	defer db.Close()
	session, node, err := client.EnrollWithDeviceProof(ctx, string(ticket), meta.Platform, seq)
	if err != nil {
		return errors.New("enrollment not confirmed; " + recovery)
	}
	if err := seq.Initialize(ctx, meta.Workspace, node.ID); err != nil {
		return errors.New("cannot persist enrollment counter; " + recovery)
	}
	blob, err := session.SealSession(keys.session)
	if err != nil {
		return errors.New("cannot protect enrollment; " + recovery)
	}
	body, _ := json.Marshal(protectedEnrollment{NodeID: node.ID, Envelope: blob})
	if err := nodePublish(dir, sessionFile, body); err != nil {
		return errors.New("cannot commit enrollment; " + recovery)
	}
	_, err = fmt.Fprintf(out, "Enrolled %s; run heartbeat to verify liveness.\n", node.ID)
	if err != nil {
		return errors.New("cannot report enrollment; " + recovery)
	}
	return nil
}
