//go:build linux && !android

package postgres

import (
	"bufio"
	"context"
	"fmt"
	"github.com/glebarez/sqlite"
	"github.com/yogasw/wick/internal/pkg/config"
	"github.com/yogasw/wick/pkg/sqlitelifecycle"
	"gorm.io/gorm"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestSourceLifecycleCoreProcess(t *testing.T) {
	p := os.Getenv("WICK_GORM_LIFECYCLE_TEST")
	if p == "" {
		return
	}
	d := NewGORM(config.Database{URL: p})
	if e := d.Exec("INSERT INTO fixture VALUES (1)").Error; e != nil {
		t.Fatal(e)
	}
	fmt.Println("CORE_READY")
	bufio.NewReader(os.Stdin).ReadByte()
}
func TestSourceLifecycleActualGORM(t *testing.T) {
	dir := t.TempDir()
	if e := os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	p := filepath.Join(dir, "fixture.db")
	d, e := gorm.Open(sqlite.Open(p), &gorm.Config{})
	if e != nil {
		t.Fatal(e)
	}
	if e = d.Exec("CREATE TABLE fixture (id INTEGER PRIMARY KEY)").Error; e != nil {
		t.Fatal(e)
	}
	raw, e := d.DB()
	if e != nil {
		t.Fatal(e)
	}
	if e = raw.Close(); e != nil {
		t.Fatal(e)
	}
	if e = os.Chmod(p, 0600); e != nil {
		t.Fatal(e)
	}
	if e = sqlitelifecycle.Provision(p); e != nil {
		t.Fatal(e)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestSourceLifecycleCoreProcess$")
	cmd.Env = append(os.Environ(), "WICK_GORM_LIFECYCLE_TEST="+p)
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
	scanner := bufio.NewScanner(out)
	ready := false
	for scanner.Scan() {
		if scanner.Text() == "CORE_READY" {
			ready = true
			break
		}
	}
	if !ready {
		t.Fatal("actual core NewGORM not ready")
	}
	ctx := context.Background()
	s, e := sqlitelifecycle.AcquireSnapshot(ctx, p)
	if e != nil {
		t.Fatal(e)
	}
	deadline, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	l, e := sqlitelifecycle.AcquireReplacement(deadline, p)
	cancel()
	if e == nil || l != nil {
		t.Fatal("cooperating replacement allowed with actual core live")
	}
	s.Close()
	in.Write([]byte("\n"))
	in.Close()
	if e = cmd.Wait(); e != nil {
		t.Fatal(e)
	}
	if s, e = sqlitelifecycle.AcquireSnapshot(ctx, p); e == nil || s != nil {
		t.Fatal("capture allowed without core")
	}
}
