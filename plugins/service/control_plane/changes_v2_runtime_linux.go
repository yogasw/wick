//go:build linux && !android

package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

const (
	twoWayStatusFile     = "two-way-status.json"
	twoWayFallbackPull   = 6 * time.Hour
	twoWayCoalesceWindow = 10 * time.Second
	twoWayDefaultDayCap  = 20 << 20
)

// changesGateAPI is the subset of *nodeclient.Session used by the transport.
type changesGateAPI interface {
	ChangesPresignPut(context.Context, string, int64) (nodeclient.ChangesPresignPut, error)
	ChangesCommit(context.Context, nodeclient.ChangesCommitRequest) (nodeclient.ChangesCommitResult, error)
	ChangesList(context.Context, map[string]string, *nodeclient.ChangesUsage) (nodeclient.ChangesList, error)
}

// gateChanges moves commit objects through Gate presigned URLs; the bytes
// go straight to R2.
type gateChanges struct {
	api   changesGateAPI
	http  *http.Client
	usage func() *nodeclient.ChangesUsage
}

func (g gateChanges) Commit(ctx context.Context, c commitRequest) error {
	sum := sha256.Sum256(c.Object)
	if hex.EncodeToString(sum[:]) != c.SHA256 {
		return errors.New("changes_v2_sha256_mismatch")
	}
	put, e := g.api.ChangesPresignPut(ctx, c.SHA256, int64(len(c.Object)))
	if e != nil {
		return fmt.Errorf("changes_v2_presign_failed: %w", e)
	}
	if put.Headers["if-none-match"] != "*" || put.Headers["x-amz-checksum-sha256"] != base64.StdEncoding.EncodeToString(sum[:]) {
		return errors.New("changes_v2_presign_headers_invalid")
	}
	r := backupV2Run{http: g.http}
	if _, e := r.put(ctx, put.URL, put.Headers, c.Object); e != nil && e.Error() != "backup_v2_upload_status_412" {
		// 412 = this exact content-addressed object is already pending (retry).
		return e
	}
	res, e := g.api.ChangesCommit(ctx, nodeclient.ChangesCommitRequest{SHA256: c.SHA256, Parent: c.Parent, Size: int64(len(c.Object)),
		HLCFrom: c.HLCFrom, HLCTo: c.HLCTo, Usage: &nodeclient.ChangesUsage{Day: c.UsageDay, Up: c.UsageUp, Down: c.UsageDown}})
	if e != nil {
		return fmt.Errorf("changes_v2_commit_failed: %w", e)
	}
	if res.Rejected {
		return &nonFastForward{Head: res.Head}
	}
	return nil
}

func (g gateChanges) Pull(ctx context.Context, cursors map[string]string) ([]pulledCommit, error) {
	cur := map[string]string{}
	for k, v := range cursors {
		cur[k] = v
	}
	var usage *nodeclient.ChangesUsage
	if g.usage != nil {
		usage = g.usage()
	}
	var out []pulledCommit
	for page := 0; page < 64; page++ {
		list, e := g.api.ChangesList(ctx, cur, usage)
		if e != nil {
			return out, e
		}
		if len(list.Resync) > 0 {
			return out, errors.New("changes_v2_resync_required: restore a backup v2 snapshot; peers behind the retained window: " + strings.Join(list.Resync, ","))
		}
		for _, it := range list.Items {
			obj, e := g.get(ctx, it)
			if e != nil {
				return out, e
			}
			out = append(out, pulledCommit{Device: it.Device, SHA256: it.SHA256, Object: obj})
			cur[it.Device] = it.SHA256
		}
		if !list.More || len(list.Items) == 0 {
			return out, nil
		}
	}
	return out, nil
}

func (g gateChanges) get(ctx context.Context, it nodeclient.ChangesItem) ([]byte, error) {
	if it.Size <= 0 || it.Size > 256<<20 {
		return nil, errors.New("changes_v2_object_too_large")
	}
	u, e := url.Parse(it.URL)
	if e != nil || u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost")) {
		return nil, errors.New("changes_v2_presigned_url_invalid")
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, it.URL, nil)
	if e != nil {
		return nil, errors.New("changes_v2_presigned_url_invalid")
	}
	res, e := g.http.Do(req)
	if e != nil {
		return nil, errors.New("changes_v2_download_transport")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("changes_v2_download_status_%d", res.StatusCode)
	}
	obj, e := io.ReadAll(io.LimitReader(res.Body, it.Size+1))
	if e != nil {
		return nil, errors.New("changes_v2_download_transport")
	}
	sum := sha256.Sum256(obj)
	if int64(len(obj)) != it.Size || hex.EncodeToString(sum[:]) != it.SHA256 {
		return nil, errors.New("changes_v2_sha256_mismatch")
	}
	return obj, nil
}

// twoWayStatus is written next to the device state for the supervisor and
// the local page. No keys, URLs or row data.
type twoWayStatus struct {
	State        string            `json:"state"` // ok|paused|failed
	Reason       string            `json:"reason,omitempty"`
	Head         string            `json:"head,omitempty"`
	Cursors      map[string]string `json:"cursors,omitempty"`
	Pending      bool              `json:"pending"`
	LastRunAt    time.Time         `json:"lastRunAt,omitzero"`
	LastPullAt   time.Time         `json:"lastPullAt,omitzero"`
	LastChangeAt time.Time         `json:"lastChangeAt,omitzero"`
	UsageDay     string            `json:"usageDay,omitempty"`
	BytesUp      int64             `json:"bytesUpToday"`
	BytesDown    int64             `json:"bytesDownToday"`
	DailyCap     int64             `json:"dailyByteCap"`
}

func readTwoWayStatus(dir string) twoWayStatus {
	var s twoWayStatus
	if raw, e := os.ReadFile(filepath.Join(dir, twoWayStatusFile)); e == nil {
		_ = json.Unmarshal(raw, &s)
	}
	return s
}

func writeTwoWayStatus(dir string, s twoWayStatus) {
	raw, e := json.MarshalIndent(s, "", "  ")
	if e != nil {
		return
	}
	tmp := filepath.Join(dir, "."+twoWayStatusFile+".tmp")
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, filepath.Join(dir, twoWayStatusFile))
	}
}

// runChangesSyncNode is "node changes-sync": one capture → commit → (pull)
// cycle on the live DB at -db, sidecar state in the device state dir.
func runChangesSyncNode(ctx context.Context, o nodeOptions, workspace, node string, session *nodeclient.Session, out io.Writer) error {
	if !filepath.IsAbs(o.backupDB) {
		return errors.New("changes_v2_db_required: pass an absolute -db path")
	}
	if _, e := os.Stat(o.backupDB); e != nil {
		return errors.New("changes_v2_db_unreadable")
	}
	k, e := nodeBackupV2Keyring(o, workspace, node)
	if e != nil {
		st := readTwoWayStatus(o.state)
		st.State, st.Reason, st.LastRunAt = "failed", backupV2Reason(e), time.Now().UTC()
		writeTwoWayStatus(o.state, st)
		return e
	}
	side, e := openSyncSide(filepath.Join(o.state, changesSideFile))
	if e != nil {
		return fmt.Errorf("changes_v2_sidecar: %w", e)
	}
	defer side.Close()
	live := openLiveForSync(o.backupDB)
	if live == nil {
		return errors.New("changes_v2_db_unreadable")
	}
	defer live.Close()
	t := &twoWaySync{device: node, dbPath: o.backupDB, live: live, side: side, keyring: k,
		clock: &hlcClock{device: node, now: time.Now}, modes: parseSyncModes(o.syncModes), exclude: parseBackupV2Exclude(o.backupExclude),
		net: netPolicy{WifiOnly: o.syncWifiOnly, Metered: o.syncMetered, DailyCap: o.syncDailyCap, Coalesce: twoWayCoalesceWindow}}
	t.transport = gateChanges{api: session, http: backupV2HTTPClient(), usage: func() *nodeclient.ChangesUsage {
		day, up, down := t.usage(context.Background())
		return &nodeclient.ChangesUsage{Day: day, Up: up, Down: down}
	}}
	prev := readTwoWayStatus(o.state)
	r, runErr := t.once(ctx, o.syncPull)
	now := time.Now().UTC()
	st := twoWayStatus{State: "ok", Head: r.Head, Cursors: r.Cursors, Pending: r.Pending, LastRunAt: now,
		LastPullAt: prev.LastPullAt, LastChangeAt: prev.LastChangeAt, DailyCap: o.syncDailyCap}
	if st.Cursors == nil {
		st.Cursors = prev.Cursors
	}
	if r.Captured > 0 {
		st.LastChangeAt = now
	}
	if o.syncPull && runErr == nil && r.Paused == "" {
		st.LastPullAt = now
	}
	st.UsageDay, st.BytesUp, st.BytesDown = t.usage(ctx)
	switch {
	case runErr != nil:
		st.State, st.Reason = "failed", backupV2Reason(runErr)
		if strings.HasPrefix(runErr.Error(), "changes_v2_") {
			st.Reason = strings.SplitN(runErr.Error(), ":", 2)[0]
		}
	case r.Paused != "":
		st.State, st.Reason = "paused", r.Paused
	}
	writeTwoWayStatus(o.state, st)
	if runErr != nil {
		return runErr
	}
	fmt.Fprintf(out, "Two-way sync captured %d pushed %d applied %d skipped %d pending %v paused %q\n", r.Captured, r.Pushed, r.Applied, r.Skipped, r.Pending, r.Paused)
	return nil
}

func parseByteCap(raw string) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return twoWayDefaultDayCap
	}
	n, e := strconv.ParseInt(raw, 10, 64)
	if e != nil || n < 0 {
		return twoWayDefaultDayCap
	}
	return n
}

func hostMetered(cfg string) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("WICK_NETWORK_METERED")))
	return cfg == "true" || v == "1" || v == "true"
}

// twoWayDue decides whether the supervisor starts a cycle: DB changed, a Gate
// wake arrived, a coalesced commit is waiting, or the slow fallback pull is
// due. Returns (run, pull). Idle = no cycle, no network call.
func twoWayDue(now time.Time, st twoWayStatus, fp, lastFP string, woken bool) (bool, bool) {
	pull := woken || st.LastPullAt.IsZero() || now.Sub(st.LastPullAt) >= twoWayFallbackPull
	switch {
	case pull:
		return true, true
	case fp != lastFP:
		return true, false
	case st.Pending && now.Sub(st.LastChangeAt) >= twoWayCoalesceWindow:
		return true, false
	}
	return false, false
}

// twoWayTick runs every few seconds while two_way_sync is on. The check is
// a file stat + header read; the device session is opened only when due.
func (c *pairingController) twoWayTick(lastFP *string) {
	if c.cfg(cfgTwoWaySync) != "true" {
		return
	}
	db, _ := resolveBackupV2DB(c.cfg(cfgSQLitePath))
	state, cred, _ := c.pairPaths()
	if state == "" || db == "" {
		return
	}
	fp, e := backupV2Fingerprint(db)
	if e != nil {
		return
	}
	woken := c.twoWayWoken.Swap(false)
	run, pull := twoWayDue(time.Now().UTC(), readTwoWayStatus(state), fp, *lastFP, woken)
	if !run {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	err := c.runProtectedNode(ctx, []string{"changes-sync", "-state", state, "-credential", cred, "-db", db,
		"-exclude", c.cfg(cfgBackupV2Exclude), "-modes", c.cfg(cfgTwoWayModes), fmt.Sprintf("-pull=%v", pull),
		fmt.Sprintf("-wifi-only=%v", c.cfg(cfgTwoWayWifiOnly) == "true"), fmt.Sprintf("-metered=%v", hostMetered(c.cfg(cfgTwoWayMetered))),
		"-daily-byte-cap", strconv.FormatInt(parseByteCap(c.cfg(cfgTwoWayDailyCap)), 10)}, io.Discard, 0)
	if err == nil {
		*lastFP = fp
	} else if woken {
		c.twoWayWoken.Store(true) // keep the wake for the next attempt
	}
}

// superviseTwoWay polls only local file metadata; see twoWayTick.
func (c *pairingController) superviseTwoWay() {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	lastFP := ""
	for range t.C {
		c.twoWayTick(&lastFP)
	}
}
