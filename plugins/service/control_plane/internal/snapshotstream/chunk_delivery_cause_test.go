package snapshotstream

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestChunkDeliveryCauseFixedLabels(t *testing.T) {
	for err, want := range map[error]string{
		nil:                                   "",
		context.DeadlineExceeded:              "request timed out",
		fmt.Errorf("x: %w", context.Canceled): "request cancelled",
		fmt.Errorf("%w: HTTP 503", errChunkDeliveryUncertain): "delivery uncertain (transport, timeout or 5xx)",
		&chunkRateLimited{}: "rate limited",
		errors.New("private chunk authority returned HTTP 403"): "authority HTTP 403",
		errors.New("private chunk authorization failed"):        "device proof unavailable",
		errors.New("secret provider text"):                      "refused",
	} {
		if got := ChunkDeliveryCause(err); got != want {
			t.Fatalf("cause(%v) = %q, want %q", err, got, want)
		}
	}
}
