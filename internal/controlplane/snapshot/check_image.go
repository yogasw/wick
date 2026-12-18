package snapshot

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
)

// CheckStagedSQLite validates a bounded image on a dedicated memory-backed
// scratch mount. It never opens the source or runs a Wick schema or scheduler;
// its scratch file and private directory are removed before returning.
func CheckStagedSQLite(ctx context.Context, scratch string, image []byte) (err error) {
	if !filepath.IsAbs(scratch) {
		return errors.New("absolute trusted memory scratch is required")
	}
	if err := verifyImage(image); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(scratch, "wick-restore-check-")
	if err != nil {
		return fmt.Errorf("create SQLite restore staging: %w", err)
	}
	defer func() {
		err = errors.Join(err, os.RemoveAll(dir))
	}()
	if err := verifyMemoryScratch(dir); err != nil {
		return err
	}
	path := filepath.Join(dir, "snapshot.sqlite")
	if err := os.WriteFile(path, image, 0600); err != nil {
		return fmt.Errorf("write SQLite restore staging: %w", err)
	}
	source := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: "mode=ro&immutable=1"}
	db, err := sql.Open("sqlite", source.String())
	if err != nil {
		return errors.New("open staged SQLite image failed")
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return errors.New("connect to staged SQLite image failed")
	}
	defer conn.Close()
	for _, pragma := range []string{"PRAGMA temp_store=MEMORY", "PRAGMA trusted_schema=OFF", "PRAGMA query_only=ON"} {
		if _, err := conn.ExecContext(ctx, pragma); err != nil {
			return errors.New("configure staged SQLite validation failed")
		}
	}
	var status string
	if err := conn.QueryRowContext(ctx, "PRAGMA main.quick_check(1)").Scan(&status); err != nil || status != "ok" {
		// SQLite diagnostics can echo application schema. Do not expose them.
		return errors.New("staged SQLite image failed integrity validation")
	}
	return ctx.Err()
}
