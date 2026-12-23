package snapshotstream

import (
	"context"
	"errors"
	"os"
	"testing"
)

func TestInspectChunkedBaselineRejectsTamperedSpool(t *testing.T) {
	ctx := t.Context()
	for _, mode := range []string{"cipher", "header", "unauthorized", "wrong intent"} {
		t.Run(mode, func(t *testing.T) {
			p, i := prepareBaselineTest(t, 2*ChunkBytes)
			allow := func(context.Context, BaselineIntent) error { return nil }
			m, d, err := InspectChunkedBaseline(ctx, p, i, allow)
			if err != nil || d == "" || len(m.ChunkSHA256s) < 2 {
				t.Fatalf("valid spool inspect: %v", err)
			}
			switch mode {
			case "cipher", "header":
				f, err := os.OpenFile(p, os.O_RDWR, 0600)
				if err != nil {
					t.Fatal(err)
				}
				offset := int64(baselineHeaderBytes + 17)
				if mode == "header" {
					offset = 0
				}
				var old [1]byte
				if _, err := f.ReadAt(old[:], offset); err != nil {
					t.Fatal(err)
				}
				old[0] ^= 1
				if _, err := f.WriteAt(old[:], offset); err != nil {
					t.Fatal(err)
				}
				f.Close()
			case "unauthorized":
				allow = func(context.Context, BaselineIntent) error { return errors.New("denied") }
			case "wrong intent":
				i.Generation++
			}
			if _, d, err := InspectChunkedBaseline(ctx, p, i, allow); err == nil || d != "" {
				t.Fatal("invalid spool accepted")
			}
			if _, err := os.Stat(p); err != nil {
				t.Fatal("uncertain spool deleted")
			}
		})
	}
}
