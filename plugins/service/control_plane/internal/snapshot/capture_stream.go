package snapshot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

// CaptureFullStream produces ciphertext without buffering a complete image in
// the Go heap. Plaintext SQLite capture still uses a bounded, trusted tmpfs;
// this is not a bypass of the scratch or swap requirements. The caller owns
// the destination and must discard partial ciphertext on any error. Publish
// only after success and after signing a format-specific manifest binding the
// returned scope, generation, key epoch, ciphertext digest, and size.
func CaptureFullStream(ctx context.Context, options CaptureOptions, codec *snapshotstream.Codec, dst io.Writer, scope snapshotstream.Scope) (snapshotstream.Scope, error) {
	if codec == nil || dst == nil || scope.Dataset != "all" || scope.PlainBytes != 0 {
		return snapshotstream.Scope{}, errors.New("full streaming capture requires an all scope with unspecified size and a configured codec")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	_, err := withCapturedImage(ctx, options, codec.MaxPlainBytes(), func(path string) ([]byte, error) {
		f, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("read streaming SQLite capture: %w", err)
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return nil, fmt.Errorf("measure consistent SQLite image: %w", err)
		}
		scope.PlainBytes = info.Size()
		return nil, codec.Seal(ctx, dst, f, scope)
	})
	if err != nil {
		return snapshotstream.Scope{}, err
	}
	return scope, nil
}
