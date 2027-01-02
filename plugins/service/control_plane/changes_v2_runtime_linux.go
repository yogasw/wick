//go:build linux && !android

package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

// changesGateAPI is the subset of *nodeclient.Session used by the transport.
type changesGateAPI interface {
	ChangesPresignPut(context.Context, string, int64) (nodeclient.ChangesPresignPut, error)
	ChangesComplete(context.Context, uint64, string, string, int64) error
	ChangesList(context.Context, map[string]uint64) (nodeclient.ChangesList, error)
}

// gateChanges moves batches through Gate presigned URLs; bytes go straight to R2.
type gateChanges struct {
	api  changesGateAPI
	http *http.Client
}

func (g gateChanges) Push(ctx context.Context, _ string, obj []byte) (uint64, error) {
	sum := sha256.Sum256(obj)
	hexSum := hex.EncodeToString(sum[:])
	put, e := g.api.ChangesPresignPut(ctx, hexSum, int64(len(obj)))
	if e != nil {
		return 0, fmt.Errorf("changes_v2_presign_failed: %w", e)
	}
	if put.Headers["if-none-match"] != "*" || put.Headers["x-amz-checksum-sha256"] != base64.StdEncoding.EncodeToString(sum[:]) {
		return 0, errors.New("changes_v2_presign_headers_invalid")
	}
	r := backupV2Run{http: g.http}
	if _, e := r.put(ctx, put.URL, put.Headers, obj); e != nil {
		return 0, e
	}
	if e := g.api.ChangesComplete(ctx, put.Seq, put.Key, hexSum, int64(len(obj))); e != nil {
		return 0, fmt.Errorf("changes_v2_complete_failed: %w", e)
	}
	return put.Seq, nil
}

func (g gateChanges) Pull(ctx context.Context, _ string, cursors map[string]uint64) ([]pulledBatch, error) {
	cur := map[string]uint64{}
	for k, v := range cursors {
		cur[k] = v
	}
	var out []pulledBatch
	for page := 0; page < 64; page++ {
		list, e := g.api.ChangesList(ctx, cur)
		if e != nil {
			return out, e
		}
		if len(list.Resync) > 0 {
			return out, errors.New("changes_v2_resync_required: restore a backup v2 snapshot for peers " + strings.Join(list.Resync, ","))
		}
		for _, it := range list.Items {
			obj, e := g.get(ctx, it)
			if e != nil {
				return out, e
			}
			out = append(out, pulledBatch{Device: it.Device, Seq: it.Seq, Object: obj})
			if it.Seq > cur[it.Device] {
				cur[it.Device] = it.Seq
			}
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

// runChangesSyncNode is "node changes-sync": one capture → push → pull cycle
// on the live DB at -db, sidecar state in the device state dir.
func runChangesSyncNode(ctx context.Context, o nodeOptions, node string, session *nodeclient.Session, out io.Writer) error {
	if !filepath.IsAbs(o.backupDB) {
		return errors.New("changes_v2_db_required: pass an absolute -db path")
	}
	if _, e := os.Stat(o.backupDB); e != nil {
		return errors.New("changes_v2_db_unreadable")
	}
	k, e := workspaceBackupKeyring()
	if e != nil {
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
	t := &twoWaySync{device: node, live: live, side: side, keyring: k, transport: gateChanges{api: session, http: backupV2HTTPClient()},
		clock: &hlcClock{device: node, now: time.Now}, modes: parseSyncModes(o.syncModes), exclude: parseBackupV2Exclude(o.backupExclude)}
	r, e := t.once(ctx, o.syncPull)
	if e != nil {
		return e
	}
	fmt.Fprintf(out, "Two-way sync captured %d pushed %d applied %d skipped %d baseline %v\n", r.Captured, r.Pushed, r.Applied, r.Skipped, r.Baseline)
	return nil
}
