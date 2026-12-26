//go:build linux && !android

package sqlitepages

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"
)

type PublicationTransport interface {
	// Lookup returns nil only for authenticated authoritative absence.
	Lookup(context.Context, PendingDelta) ([]byte, error)
	// Publish sends the exact already sealed bytes and returns an exact signed
	// receipt. Lost/ambiguous outcomes must never imply successful delivery.
	Publish(context.Context, PendingDelta, io.Reader) ([]byte, error)
}
type TickResult string

const (
	TickPublished TickResult = "published"
	TickUpToDate  TickResult = "up_to_date"
	TickFailed    TickResult = "failed"
)

// Runner is a private orchestration seam, not a production supervisor.
// Every capability must come from independently reviewed trusted bindings.
// Capture must return an owner-private immutable detached image and cleanup.
// Unwrap returns a purpose-bound physical delta key owned by the caller;
// returned bytes are zeroed after each tick. The real device-state lock,
// signed policy, recipient identity and private transport remain required.
type Runner struct {
	Journal                        Journal
	Authorize                      func(context.Context) error
	Unwrap                         func(context.Context) ([]byte, error)
	Capture                        func(context.Context) (*os.File, func() error, error)
	VerifyScratchEmpty             func(context.Context) error
	Transport                      PublicationTransport
	Verify                         ReceiptVerifier
	MaxImageBytes, MaxChangedBytes int64
	mu                             sync.Mutex
}

func (r *Runner) Tick(ctx context.Context) (TickResult, error) {
	if r == nil || r.Authorize == nil || r.Unwrap == nil || r.Capture == nil || r.VerifyScratchEmpty == nil || r.Transport == nil || r.Verify == nil ||
		r.MaxImageBytes < 512 || r.MaxImageBytes > 512<<20 || r.MaxChangedBytes < 512 || r.MaxChangedBytes > r.MaxImageBytes {
		return TickFailed, ErrJournal
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.Authorize(ctx); err != nil {
		return TickFailed, ErrJournal
	}
	if r.VerifyScratchEmpty(ctx) != nil {
		return TickFailed, ErrCapture
	}
	key, err := r.Unwrap(ctx)
	if err != nil || len(key) != 32 {
		clear(key)
		return TickFailed, ErrJournal
	}
	defer clear(key)
	pending, err := r.Journal.Prepare(ctx, key, nil, 0, r.MaxImageBytes, r.MaxChangedBytes, r.Verify)
	if errors.Is(err, ErrNoPending) {
		if err = r.Authorize(ctx); err != nil {
			return TickFailed, ErrJournal
		}
		pending, err = r.prepareCapture(ctx, key)
	}
	if errors.Is(err, ErrNoChanges) {
		return TickUpToDate, nil
	}
	if err != nil {
		return TickFailed, err
	}
	if err = r.Authorize(ctx); err != nil {
		return TickFailed, ErrJournal
	}
	if r.VerifyScratchEmpty(ctx) != nil {
		return TickFailed, ErrCapture
	}
	receipt, err := r.Transport.Lookup(ctx, pending)
	if err != nil {
		return TickFailed, err
	}
	if receipt == nil {
		if err = r.Authorize(ctx); err != nil {
			return TickFailed, ErrJournal
		}
		f, err := r.Journal.OpenPending(pending)
		if err != nil {
			return TickFailed, err
		}
		receipt, err = r.Transport.Publish(ctx, pending, f)
		closeErr := f.Close()
		if err != nil || closeErr != nil || len(receipt) == 0 {
			return TickFailed, ErrJournal
		}
	}
	if err = r.Authorize(ctx); err != nil {
		return TickFailed, ErrJournal
	}
	if err = r.Journal.Acknowledge(ctx, key, pending, receipt, r.MaxImageBytes, r.Verify); err != nil {
		return TickFailed, err
	}
	return TickPublished, nil
}

// prepareCapture removes plaintext before any network publication or retry.
func (r *Runner) prepareCapture(ctx context.Context, key []byte) (p PendingDelta, retErr error) {
	target, cleanup, captureErr := r.Capture(ctx)
	defer func() {
		if target != nil {
			if err := target.Close(); err != nil {
				retErr = ErrCapture
			}
		}
		if cleanup != nil {
			if err := cleanup(); err != nil {
				retErr = ErrCapture
			}
		}
		if r.VerifyScratchEmpty(ctx) != nil {
			retErr = ErrCapture
		}
	}()
	var drift *VerifiedSchemaDriftError
	if errors.As(captureErr, &drift) && drift != nil && target == nil && cleanup != nil {
		// The deferred cleanup and empty-scratch check must succeed before the
		// caller may see the typed transition and propose a metadata-only stage.
		return PendingDelta{}, drift
	}
	if captureErr != nil || target == nil || cleanup == nil {
		return PendingDelta{}, ErrCapture
	}
	st, err := target.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0600 || st.Size() > r.MaxImageBytes {
		return PendingDelta{}, ErrCapture
	}
	if err = r.Authorize(ctx); err != nil {
		return PendingDelta{}, ErrJournal
	}
	return r.Journal.Prepare(ctx, key, target, st.Size(), r.MaxImageBytes, r.MaxChangedBytes, r.Verify)
}
