//go:build linux && !android

package sqlitepages

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/glebarez/go-sqlite"
)

type fixturePublication struct {
	count     int
	committed PendingDelta
	receipt   []byte
	body      []byte
}

func (f *fixturePublication) Lookup(_ context.Context, p PendingDelta) ([]byte, error) {
	if len(f.receipt) == 0 {
		return nil, nil
	}
	if p != f.committed {
		return nil, errors.New("fixture wrong receipt scope")
	}
	return bytes.Clone(f.receipt), nil
}
func (f *fixturePublication) Publish(_ context.Context, p PendingDelta, r io.Reader) ([]byte, error) {
	f.count++
	b, err := io.ReadAll(r)
	if err != nil || int64(len(b)) != p.Identity.Bytes || sha256.Sum256(b) != p.Identity.SHA {
		return nil, errors.New("fixture exact bytes mismatch")
	}
	f.committed = p
	f.body = b
	f.receipt = []byte("fixture-committed-receipt")
	return nil, errors.New("simulated lost successful publication response")
}

func TestPhysicalRunnerCaptureRetryReplay(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	if e := os.Chmod(root, 0700); e != nil {
		t.Fatal(e)
	}
	dir := filepath.Join(root, "journal")
	if e := os.Mkdir(dir, 0700); e != nil {
		t.Fatal(e)
	}
	src := filepath.Join(root, "source.sqlite")
	db, e := sql.Open("sqlite", src)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	if _, e = db.Exec("PRAGMA journal_mode=WAL; CREATE TABLE t(id INTEGER PRIMARY KEY,b BLOB)"); e != nil {
		t.Fatal(e)
	}
	for n := 1; n <= 80; n++ {
		if _, e = db.Exec("INSERT INTO t VALUES(?,zeroblob(3900))", n); e != nil {
			t.Fatal(e)
		}
	}
	if e = os.Chmod(src, 0600); e != nil {
		t.Fatal(e)
	}
	const max = 8 << 20
	basefile := filepath.Join(root, "base.sqlite")
	baseim, e := CaptureOnline(ctx, src, basefile, max, func(context.Context) error { return nil })
	if e != nil {
		t.Fatal(e)
	}
	base, e := os.Open(basefile)
	if e != nil {
		t.Fatal(e)
	}
	defer base.Close()
	index, e := Index(ctx, base, baseim.Size, max, 1)
	if e != nil {
		t.Fatal(e)
	}
	initial := []byte("fixture-baseline-receipt")
	h := receiptHash(initial)
	scope := DeltaScope{Workspace: "lab", Sender: "kilo", Receiver: "kilo", Dataset: "all", KeyID: "physical", KeyEpoch: 1, RootReceiptSHA256: h, PreviousReceiptSHA256: h, Generation: 1}
	key := bytes.Repeat([]byte{18}, 32)
	initialID := CipherIdentity{Bytes: 99, SHA: sha256.Sum256([]byte("fixture baseline"))}
	pub := &fixturePublication{}
	allowed := true
	authorize := func(context.Context) error {
		if !allowed {
			return errors.New("revoked fixture lease")
		}
		return nil
	}
	verify := func(_ context.Context, s DeltaScope, image Image, id CipherIdentity, receipt []byte) error {
		if !allowed {
			return ErrJournal
		}
		if s == scope && image == baseim && id == initialID && bytes.Equal(receipt, initial) {
			return nil
		}
		if s == pub.committed.Scope && image == pub.committed.Target && id == pub.committed.Identity && bytes.Equal(receipt, pub.receipt) && len(receipt) > 0 {
			return nil
		}
		return ErrJournal
	}
	journal := Journal{Dir: dir}
	if e = journal.Initialize(ctx, key, scope, index, initialID, initial, max, verify); e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec("UPDATE t SET b=? WHERE id IN (2,7)", bytes.Repeat([]byte{7}, 3900)); e != nil {
		t.Fatal(e)
	}
	captures := 0
	capture := func(ctx context.Context) (*os.File, func() error, error) {
		captures++
		scratch, e := os.MkdirTemp(root, "capture-")
		if e != nil {
			return nil, nil, e
		}
		clean := func() error { return os.RemoveAll(scratch) }
		path := filepath.Join(scratch, "target.sqlite")
		if _, e = CaptureOnline(ctx, src, path, max, authorize); e != nil {
			return nil, clean, e
		}
		f, e := os.Open(path)
		return f, clean, e
	}
	runner := &Runner{Journal: journal, Authorize: authorize, Unwrap: func(context.Context) ([]byte, error) { return bytes.Clone(key), nil }, Capture: capture, VerifyScratchEmpty: func(context.Context) error {
		paths, err := filepath.Glob(filepath.Join(root, "capture-*"))
		if err != nil || len(paths) != 0 {
			return ErrCapture
		}
		return nil
	}, Transport: pub, Verify: verify, MaxImageBytes: max, MaxChangedBytes: 64 << 10}
	result, e := runner.Tick(ctx)
	if result != TickFailed || e == nil || pub.count != 1 || captures != 1 {
		t.Fatalf("lost ack test: %s %v %d %d", result, e, pub.count, captures)
	}
	allowed = false
	result, e = runner.Tick(ctx)
	if result != TickFailed || e == nil || pub.count != 1 || captures != 1 {
		t.Fatal("revocation retried or recaptured")
	}
	allowed = true
	result, e = runner.Tick(ctx)
	if result != TickPublished || e != nil || pub.count != 1 || captures != 1 {
		t.Fatalf("exact receipt retry failed: %s %v %d %d", result, e, pub.count, captures)
	}
	sealed, e := os.OpenFile(filepath.Join(root, "received.enc"), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		t.Fatal(e)
	}
	defer sealed.Close()
	if _, e = sealed.Write(pub.body); e != nil {
		t.Fatal(e)
	}
	out, e := os.OpenFile(filepath.Join(root, "restored.sqlite"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if e != nil {
		t.Fatal(e)
	}
	e = ReplaySealedDelta(ctx, sealed, pub.committed.Identity, func(ctx context.Context, s DeltaScope, id CipherIdentity) error {
		return verify(ctx, s, pub.committed.Target, id, pub.receipt)
	}, key, pub.committed.Scope, base, baseim, out, max, 64<<10)
	out.Close()
	if e != nil {
		t.Fatal(e)
	}
	// Query the detached restored image, not the live source.
	restored, e := sql.Open("sqlite", "file:"+filepath.Join(root, "restored.sqlite")+"?mode=ro&immutable=1")
	if e != nil {
		t.Fatal(e)
	}
	defer restored.Close()
	var n int
	var check string
	if e = restored.QueryRow("SELECT count(*) FROM t WHERE id IN (2,7) AND substr(b,1,1)=X'07'").Scan(&n); e != nil || n != 2 {
		t.Fatalf("restored records %d %v", n, e)
	}
	if e = restored.QueryRow("PRAGMA quick_check").Scan(&check); e != nil || check != "ok" {
		t.Fatal("restore integrity")
	}
	result, e = runner.Tick(ctx)
	if result != TickUpToDate || e != nil || pub.count != 1 {
		t.Fatalf("unchanged source uploaded again: %s %v", result, e)
	}
}

func TestVerifiedSchemaDriftRequiresSuccessfulCleanup(t *testing.T) {
	ctx := t.Context()
	drift := &VerifiedSchemaDriftError{TargetSHA256: strings.Repeat("a", 64)}
	cleaned := false
	r := Runner{Capture: func(context.Context) (*os.File, func() error, error) {
		return nil, func() error { cleaned = true; return nil }, drift
	}, VerifyScratchEmpty: func(context.Context) error {
		if !cleaned {
			return ErrCapture
		}
		return nil
	}}
	_, e := r.prepareCapture(ctx, nil)
	var actual *VerifiedSchemaDriftError
	if !errors.As(e, &actual) || actual == nil || actual.TargetSHA256 != drift.TargetSHA256 || !cleaned {
		t.Fatal("verified drift cleanup not retained")
	}
	r.Capture = func(context.Context) (*os.File, func() error, error) {
		return nil, func() error { return ErrCapture }, drift
	}
	if _, e = r.prepareCapture(ctx, nil); !errors.Is(e, ErrCapture) || errors.Is(e, ErrVerifiedSchemaDrift) {
		t.Fatal("failed cleanup authorized drift")
	}
	r.Capture = func(context.Context) (*os.File, func() error, error) { return nil, nil, drift }
	if _, e = r.prepareCapture(ctx, nil); !errors.Is(e, ErrCapture) || errors.Is(e, ErrVerifiedSchemaDrift) {
		t.Fatal("missing cleanup authorized drift")
	}
}
