//go:build linux && !android

package sqlitelifecycle

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestCoreHelper(t *testing.T) {
	p := os.Getenv("WICK_LIFECYCLE_SYNTHETIC_TEST")
	if p == "" {
		return
	}
	l, e := AcquireCoreIfProvisioned(context.Background(), p)
	if e != nil || l == nil {
		t.Fatal("core error", e)
	}
	defer l.Close()
	fmt.Println("held")
	bufio.NewReader(os.Stdin).ReadByte()
}
func TestCrossProcessLifecycle(t *testing.T) {
	dir := t.TempDir()
	if e := os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	p := filepath.Join(dir, "synthetic.db")
	if e := os.WriteFile(p, []byte("synthetic"), 0600); e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	if l, e := AcquireCoreIfProvisioned(ctx, p); e != nil || l != nil {
		t.Fatal("unprovisioned core changed", e)
	}
	if _, e := AcquireSnapshot(ctx, p); e == nil {
		t.Fatal("unprovisioned capture")
	}
	if e := Provision(p); e != nil {
		t.Fatal(e)
	}
	if _, e := AcquireSnapshot(ctx, p); e == nil {
		t.Fatal("capture without core")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestCoreHelper$")
	cmd.Env = append(os.Environ(), "WICK_LIFECYCLE_SYNTHETIC_TEST="+p)
	in, e := cmd.StdinPipe()
	if e != nil {
		t.Fatal(e)
	}
	out, e := cmd.StdoutPipe()
	if e != nil {
		t.Fatal(e)
	}
	if e = cmd.Start(); e != nil {
		t.Fatal(e)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	line, e := bufio.NewReader(out).ReadString('\n')
	if e != nil || line != "held\n" {
		t.Fatal("helper did not hold", line, e)
	}
	snap, e := AcquireSnapshot(ctx, p)
	if e != nil {
		t.Fatal(e)
	}
	for _, f := range []func(context.Context, string) (*Lease, error){AcquireMigrationIfProvisioned, AcquireReplacement} {
		deadline, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		l, e := f(deadline, p)
		cancel()
		if l != nil {
			l.Close()
			t.Fatal("exclusive lease while snapshot")
		}
		if e == nil {
			t.Fatal("unexpected success")
		}
	}
	if e = snap.Recheck(ctx); e != nil {
		t.Fatal(e)
	}
	snap.Close()
	migration, e := AcquireMigrationIfProvisioned(ctx, p)
	if e != nil || migration == nil {
		t.Fatal(e)
	}
	migration.Close()
	// Source identity cannot be replaced by a cooperating installer until the core exits.
	deadline, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	l, e := AcquireReplacement(deadline, p)
	cancel()
	if e == nil || l != nil {
		t.Fatal("replacement while core live")
	}
	snap, e = AcquireSnapshot(ctx, p)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.Rename(p, p+".old"); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(p, []byte("replacement"), 0600); e != nil {
		t.Fatal(e)
	}
	if e = snap.Recheck(ctx); e == nil {
		t.Fatal("rogue replacement not detected")
	}
	snap.Close()
	in.Write([]byte("\n"))
	in.Close()
	if e = cmd.Wait(); e != nil {
		t.Fatal(e)
	}
	if l, e = AcquireCoreIfProvisioned(ctx, p); e == nil || l != nil {
		t.Fatal("stale marker accepted")
	}
	if e = os.Remove(p); e != nil {
		t.Fatal(e)
	}
	if e = os.Rename(p+".old", p); e != nil {
		t.Fatal(e)
	}
	replacement, e := AcquireReplacement(ctx, p)
	if e != nil {
		t.Fatal(e)
	}
	replacement.Close()
}
