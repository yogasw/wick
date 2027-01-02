//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"golang.org/x/sys/unix"
)

var pairWorkspace = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func (c *pairingController) pairPaths() (state, credential string, defaults bool) {
	state, credential = c.cfg(cfgPairState), c.cfg(cfgPairCredential)
	if state != "" || credential != "" {
		return state, credential, false
	}
	home, err := os.UserHomeDir()
	if err != nil || !canonicalNodePath(home) {
		return "", "", false
	}
	return filepath.Join(home, ".local", "state", "wick-control-plane", "device"), filepath.Join(home, ".config", "wick-control-plane", "device-key"), true
}

func absent(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Lstat(path)
	return errors.Is(err, os.ErrNotExist)
}

// For creation, walk a relative path from a canonical owned home using only
// directory descriptors, no symlinks and no group/world writable parents.
func privatePairParent(home, path string) (*os.File, error) {
	rel, err := filepath.Rel(home, path)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return nil, errors.New("invalid provisioning path")
	}
	fd, err := unix.Open(home, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	verify := func(fd int) bool {
		var st unix.Stat_t
		var fs unix.Statfs_t
		return unix.Fstat(fd, &st) == nil && st.Uid == uint32(os.Geteuid()) && st.Mode&0022 == 0 && unix.Fstatfs(fd, &fs) == nil && fs.Type != unix.TMPFS_MAGIC && fs.Type != unix.RAMFS_MAGIC
	}
	if !verify(fd) {
		unix.Close(fd)
		return nil, errors.New("unsafe provisioning home")
	}
	for _, part := range strings.Split(rel, string(os.PathSeparator)) {
		next, e := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if errors.Is(e, unix.ENOENT) {
			if e = unix.Mkdirat(fd, part, 0700); e == nil {
				e = unix.Fsync(fd)
			}
			if e == nil {
				next, e = unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			}
		}
		unix.Close(fd)
		if e != nil {
			return nil, e
		}
		if !verify(next) {
			unix.Close(next)
			return nil, errors.New("unsafe provisioning parent")
		}
		fd = next
	}
	return os.NewFile(uintptr(fd), path), nil
}

func provisionPairPaths(state, credential string) error {
	home, err := os.UserHomeDir()
	if err != nil || !canonicalNodePath(home) || !absent(state) || !absent(credential) {
		return errors.New("existing state must not be replaced")
	}
	a, err := privatePairParent(home, filepath.Dir(state))
	if err != nil {
		return err
	}
	defer a.Close()
	b, err := privatePairParent(home, filepath.Dir(credential))
	if err != nil {
		return err
	}
	defer b.Close()
	// Never auto-recreate one side of a partially provisioned installation.
	if err = unix.Mkdirat(int(a.Fd()), filepath.Base(state), 0700); err != nil {
		return err
	}
	if err = a.Sync(); err != nil {
		return err
	}
	fd, err := unix.Openat(int(b.Fd()), filepath.Base(credential), unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), credential)
	var raw [32]byte
	defer clear(raw[:])
	_, rerr := rand.Read(raw[:])
	if rerr != nil {
		f.Close()
		return rerr
	}
	n, werr := f.Write(raw[:])
	if n != len(raw) && werr == nil {
		werr = io.ErrShortWrite
	}
	return errors.Join(werr, f.Sync(), f.Close(), b.Sync())
}

func (c *pairingController) inspect(ctx context.Context) pairingStatus {
	state, cred, defaults := c.pairPaths()
	physicalStatus, physicalProgress := c.physicalObservation()
	s := pairingStatus{PhysicalStatus: physicalStatus, PhysicalProgress: physicalProgress, State: state, Credential: cred, MappingStatus: c.mappingStatus, LogicalStatus: c.logicalStatus, LogicalCursor: c.logicalCursor, JoinStatus: c.joinStatus, JoinR2Status: c.joinR2Status, LogicalMatchStatus: c.logicalMatchStatus, Detail: "Configure an existing protected device state and credential in the service settings, or clear both overrides to use the default paths."}
	if defaults && absent(state) && absent(cred) {
		s.Fresh = true
		s.Provision = true
		s.Detail = "A new local device identity can be prepared. Confirm that its state and credential will not be backed up or restored together."
		return s
	}
	dir, lock, err := nodeState(state)
	if err != nil {
		if errors.Is(err, errNodeStateBusy) {
			s.Busy = true
			s.Detail = "A protected device operation holds the state lock. Pairing verification is temporarily paused; do not pair again or replace keys."
			if readonly, openErr := openNodeStateDirectory(state); openErr == nil {
				defer readonly.Close()
				s.Baseline = observeLocalBaseline(nodeOptions{state: state, credential: cred}, readonly, true)
			}
		} else {
			s.Detail = "Protected local state is unavailable or incomplete. Verify provisioning; never recreate a lost identity."
		}
		return s
	}
	defer dir.Close()
	defer lock.Close()
	s.Baseline = observeLocalBaseline(nodeOptions{state: state, credential: cred}, dir, false)
	keys, err := nodeKeys(cred, state)
	if err != nil {
		s.Detail = "Protected credential unavailable. Never replace a credential for an existing identity."
		return s
	}
	defer keys.clear()
	if absent(filepath.Join(state, deviceFile)) {
		if !absent(filepath.Join(state, sessionFile)) || !absent(filepath.Join(state, attemptFile)) || !absent(filepath.Join(state, sequenceFile)) {
			s.Detail = "Existing enrollment artifacts require recovery; identity must not be recreated."
			return s
		}
		s.Fresh = true
		s.Detail = "Protected local storage is ready. Generate a pairing token in your trusted Gate."
		return s
	}
	meta, key, err := loadNode(state, keys)
	if err != nil {
		s.Detail = "Protected device identity cannot be opened. Recover or revoke it; do not replace it."
		return s
	}
	fp, err := nodeclient.Fingerprint(&key.PublicKey)
	if err != nil {
		return s
	}
	client, err := nodeclient.New(meta.Origin, meta.Workspace, c.roots, key)
	if err != nil {
		s.Detail = "Saved device endpoint is invalid."
		return s
	}
	s.Prepared = true
	s.Origin = meta.Origin
	s.Workspace = meta.Workspace
	s.Fingerprint = fp
	if absent(filepath.Join(state, sessionFile)) {
		if !absent(filepath.Join(state, attemptFile)) || !absent(filepath.Join(state, sequenceFile)) {
			s.Detail = "An earlier pairing attempt was not confirmed locally. Verify or revoke the device in Gate; no automatic retry."
			return s
		}
		s.Available = true
		s.Detail = "Identity prepared. Use a pairing token from the same Gate origin and workspace."
		return s
	}
	var enrolled protectedEnrollment
	if nodeReadJSON(filepath.Join(state, sessionFile), &enrolled) != nil {
		s.Detail = "Stored enrollment is unavailable. Recovery required."
		return s
	}
	db, seq, err := nodeSequences(ctx, state, false)
	if err != nil {
		s.Detail = "Stored enrollment has no usable durable counter. Recovery required."
		return s
	}
	defer db.Close()
	if _, err = client.ResumeSession(keys.session, enrolled.Envelope, nodeclient.SessionIdentity{NodeID: enrolled.NodeID, Platform: meta.Platform, Device: &key.PublicKey}, seq); err != nil {
		s.Detail = "Protected enrollment cannot be verified locally. Recovery required."
		return s
	}
	s.Enrolled = true
	s.NodeID = enrolled.NodeID
	s.Detail = "Enrollment is stored and protected locally. Verify a heartbeat to confirm the live registry connection."
	s.Version = c.version(ctx)
	s.HeartbeatReady = s.Version != ""
	if c.lastScope == pairScope(s) {
		s.LastHeartbeat = c.lastHeartbeat
	}
	return s
}

func (c *pairingController) prepare(ctx context.Context, s pairingStatus, origin, workspace string) error {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || (u.Path != "" && u.Path != "/") || !pairWorkspace.MatchString(workspace) || len(origin) > 261 {
		return errors.New("invalid Gate configuration")
	}
	if s.Provision {
		if err = provisionPairPaths(s.State, s.Credential); err != nil {
			return err
		}
	}
	return runNode(ctx, []string{"prepare", "-state", s.State, "-credential", s.Credential, "-origin", origin, "-workspace", workspace}, io.Discard, nil, c.roots)
}

func (c *pairingController) enroll(ctx context.Context, s pairingStatus, ticket []byte) error {
	return runNode(ctx, []string{"enroll", "-state", s.State, "-credential", s.Credential}, io.Discard, func() ([]byte, error) { return bytes.Clone(ticket), nil }, c.roots)
}

func (c *pairingController) heartbeat(ctx context.Context, s pairingStatus) error {
	// runNode treats a cancelled CLI heartbeat as success when exiting the
	// command; require confirmed nonempty output and a still-live request.
	var out bytes.Buffer
	previous, previousScope := c.rebaselineAssignment, c.rebaselineAssignmentScope
	observation := c.nativeRuntimeObservation()
	err := runNodeObserved(ctx, []string{"heartbeat", "-state", s.State, "-credential", s.Credential, "-version", s.Version}, &out, nil, c.roots, nil, false, &observation)
	if err != nil || ctx.Err() != nil || strings.TrimSpace(out.String()) != "Heartbeat verified for "+s.NodeID {
		// An unconfirmed heartbeat (device lock busy with the validator or the
		// supervisor, transport error) says nothing about the assignment: keep
		// the last authenticated hint so the running validation is not idled.
		// Only a confirmed heartbeat replaces or clears it. The hint is never a
		// grant; the validator still polls and verifies the signed permit.
		c.physicalWake.observe(pairScope(s), nil)
		return errors.New("heartbeat not confirmed")
	}
	c.rebaselineAssignment = nil
	c.rebaselineAssignmentScope = ""
	if c.joinR2RuntimeEnabled() && observation.RebaselineValidation != nil {
		c.rebaselineAssignment = observation.RebaselineValidation
		c.rebaselineAssignmentScope = pairScope(s)
		if rebaselineAssignmentChanged(previous, c.rebaselineAssignment, previousScope, c.rebaselineAssignmentScope) {
			c.joinR2Next = time.Time{}
		}
	}
	if c.physicalManagesHeartbeat() {
		c.physicalWake.observe(pairScope(s), observation.SyncWake)
	} else {
		c.physicalWake.observe(pairScope(s), nil)
	}
	c.lastScope = pairScope(s)
	c.lastHeartbeat = time.Now().UTC().Format(time.RFC3339)
	return nil
}
