//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

// Bulk staged read: one open_bulk proof pass, then token-keyed range reads in
// parallel. Each chunk is still verified locally (size + SHA-256 from the
// permit-pinned manifest) before the cache keeps it.
type rebaselineValidationBulkTransport interface {
	OpenRebaselineValidationBulk(context.Context, nodeclient.VerifiedRebaselineValidationPermit) (*nodeclient.RebaselineValidationBulk, error)
	ReadRebaselineValidationChunks(context.Context, nodeclient.VerifiedRebaselineValidationPermit, *nodeclient.RebaselineValidationBulk, []snapshotstream.ImmutableChunkRequest) ([][]byte, error)
}

var _ rebaselineValidationBulkTransport = (*nodeclient.Session)(nil)

// The download runs on its own bounded context, not the 3-minute service
// tick: a tick starts it (or waits on it), and later ticks resume from the
// verified cache. After validationBulkMaxFailures failed runs for one
// operation the per-chunk path takes over.
var (
	validationBulkBudget      = 20 * time.Minute
	validationBulkRange       = 4
	validationBulkParallel    = 4
	validationBulkMaxFailures = 3
)

type validationBulkRun struct {
	done chan struct{}
	err  error
}

var validationBulk = struct {
	sync.Mutex
	runs     map[string]*validationBulkRun
	failures map[string]int
}{runs: map[string]*validationBulkRun{}, failures: map[string]int{}}

// validationBulkStart returns the running (or newly started) download for
// the operation, or nil when bulk is disabled for it after repeated failures.
func validationBulkStart(operationID string, run func(context.Context) error) *validationBulkRun {
	validationBulk.Lock()
	defer validationBulk.Unlock()
	if r := validationBulk.runs[operationID]; r != nil {
		select {
		case <-r.done:
			// Hand the finished run (and its error) to exactly one tick.
			delete(validationBulk.runs, operationID)
			return r
		default:
			return r
		}
	}
	if validationBulk.failures[operationID] >= validationBulkMaxFailures {
		return nil
	}
	r := &validationBulkRun{done: make(chan struct{})}
	validationBulk.runs[operationID] = r
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), validationBulkBudget)
		defer cancel()
		err := run(ctx)
		validationBulk.Lock()
		if errors.Is(err, errValidationBulkUnsupported) {
			validationBulk.failures[operationID] = validationBulkMaxFailures
		} else if err != nil {
			validationBulk.failures[operationID]++
		} else {
			delete(validationBulk.failures, operationID)
		}
		r.err = err
		validationBulk.Unlock()
		close(r.done)
	}()
	return r
}

// validationBulkDownload fetches every missing chunk by contiguous ranges.
// A bulk token refused as expired or replaced is reopened once.
func validationBulkDownload(ctx context.Context, bt rebaselineValidationBulkTransport, permit nodeclient.VerifiedRebaselineValidationPermit,
	cache *snapshotstream.JoinChunkCache, missing []int, authorize func(context.Context) error) error {
	if len(missing) == 0 {
		return nil
	}
	token, err := bt.OpenRebaselineValidationBulk(ctx, permit)
	if err != nil {
		// A Gate without the bulk route answers 404: use the per-chunk path.
		if strings.Contains(err.Error(), "status=404") {
			return fmt.Errorf("%w: %w", errValidationBulkUnsupported, err)
		}
		return fmt.Errorf("rebaseline_validator_bulk_open: %w", err)
	}
	size := min(validationBulkRange, token.MaxChunks)
	var ranges [][]int
	for _, k := range missing {
		if n := len(ranges); n > 0 && len(ranges[n-1]) < size && ranges[n-1][len(ranges[n-1])-1] == k-1 {
			ranges[n-1] = append(ranges[n-1], k)
			continue
		}
		ranges = append(ranges, []int{k})
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var (
		tokenMu sync.Mutex
		reopen  bool
		cacheMu sync.Mutex
		wg      sync.WaitGroup
	)
	current := func() *nodeclient.RebaselineValidationBulk {
		tokenMu.Lock()
		defer tokenMu.Unlock()
		return token
	}
	renew := func(old *nodeclient.RebaselineValidationBulk) error {
		tokenMu.Lock()
		defer tokenMu.Unlock()
		if token != old {
			return nil
		}
		if reopen {
			return errors.New("bulk token already reopened")
		}
		t, e := bt.OpenRebaselineValidationBulk(ctx, permit)
		if e != nil {
			return e
		}
		token, reopen = t, true
		return nil
	}
	jobs := make(chan []int)
	worker := func() {
		defer wg.Done()
		for idx := range jobs {
			reqs := make([]snapshotstream.ImmutableChunkRequest, len(idx))
			for j, k := range idx {
				r, e := cache.Request(k)
				if e != nil {
					cancel(e)
					return
				}
				reqs[j] = r
			}
			t := current()
			parts, e := bt.ReadRebaselineValidationChunks(ctx, permit, t, reqs)
			if e != nil && validationBulkTokenRefused(e) {
				if e = renew(t); e == nil {
					parts, e = bt.ReadRebaselineValidationChunks(ctx, permit, current(), reqs)
				}
			}
			if e != nil {
				cancel(fmt.Errorf("rebaseline_validator_bulk_read index=%d: %w", idx[0], e))
				return
			}
			cacheMu.Lock()
			for j, k := range idx {
				data := parts[j]
				_, e = cache.Step(ctx, k, authorize, func(context.Context, snapshotstream.ImmutableChunkRequest) (io.ReadCloser, error) {
					return io.NopCloser(bytes.NewReader(data)), nil
				})
				clear(data)
				if e != nil {
					break
				}
			}
			cacheMu.Unlock()
			if e != nil {
				cancel(fmt.Errorf("rebaseline_validator_bulk_cache index=%d: %w", idx[0], e))
				return
			}
		}
	}
	for range min(validationBulkParallel, len(ranges)) {
		wg.Add(1)
		go worker()
	}
feed:
	for _, r := range ranges {
		select {
		case jobs <- r:
		case <-ctx.Done():
			break feed
		}
	}
	close(jobs)
	wg.Wait()
	if c := context.Cause(ctx); c != nil && !errors.Is(c, context.Canceled) {
		return c
	}
	return ctx.Err()
}

var errValidationBulkUnsupported = errors.New("rebaseline_validator_bulk_unsupported")

func validationBulkTokenRefused(e error) bool {
	var r *nodeclient.RebaselineValidationRefused
	return errors.As(e, &r) && strings.Contains(r.Reason, "bulk_token_")
}
