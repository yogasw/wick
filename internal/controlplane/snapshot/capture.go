package snapshot

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/glebarez/go-sqlite"
)

// CaptureOptions names a trusted local SQLite source and a dedicated scratch
// mount. The caller must ensure that swap is disabled or encrypted. This
// operation is deliberately limited to a full logical image, not a projection.
type CaptureOptions struct {
	Source  string
	Scratch string
}

// CaptureSealed captures committed SQLite state, including committed WAL
// pages, without checkpointing or replacing the source. Returns ciphertext
// only. Plaintext staging is private and allowed only on verified tmpfs.
func CaptureSealed(ctx context.Context, options CaptureOptions, key []byte, scope Scope) ([]byte, error) {
	if scope.Dataset != "all" {
		return nil, errors.New("full SQLite capture requires the all dataset scope")
	}
	if _, err := cipherFor(key); err != nil {
		return nil, err
	}
	if _, err := associatedData(scope); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return withCapturedImage(ctx, options, maxImage, func(path string) ([]byte, error) {
		f, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("read SQLite capture: %w", err)
		}
		defer f.Close()
		image, err := io.ReadAll(io.LimitReader(f, maxImage+1))
		defer clear(image)
		if err != nil {
			return nil, fmt.Errorf("read SQLite image: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		sealed, err := Seal(key, scope, image)
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			clear(sealed)
			return nil, err
		}
		return sealed, nil
	})
}

func withCapturedImage(ctx context.Context, opts CaptureOptions, limit int64, use func(string) ([]byte, error)) (output []byte, err error) {
	if opts.Source == "" || !filepath.IsAbs(opts.Scratch) {
		return nil, errors.New("SQLite source and absolute trusted scratch mount are required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(opts.Scratch, "wick-snapshot-")
	if err != nil {
		return nil, fmt.Errorf("create private SQLite staging: %w", err)
	}
	defer func() {
		if cleanupErr := os.RemoveAll(dir); cleanupErr != nil {
			clear(output)
			output = nil
			err = errors.Join(err, fmt.Errorf("remove private SQLite staging: %w", cleanupErr))
		}
	}()
	if err := verifyMemoryScratch(dir); err != nil {
		return nil, err
	}
	dst := filepath.Join(dir, "snapshot.sqlite")
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("reserve SQLite staging image: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("close SQLite staging placeholder: %w", err)
	}
	if err := vacuumInto(ctx, opts.Source, dst, limit); err != nil {
		return nil, err
	}
	return use(dst)
}

func vacuumInto(ctx context.Context, source, dst string, limit int64) error {
	abs, err := filepath.Abs(source)
	if err != nil {
		return fmt.Errorf("resolve SQLite source: %w", err)
	}
	path := filepath.ToSlash(abs)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	sourceURL := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", sourceURL.String())
	if err != nil {
		return fmt.Errorf("open SQLite source: %w", err)
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("connect to SQLite source: %w", err)
	}
	defer conn.Close()
	for _, pragma := range []string{
		"PRAGMA temp_store = MEMORY",
		"PRAGMA trusted_schema = OFF",
		"PRAGMA busy_timeout = 5000",
	} {
		if _, err := conn.ExecContext(ctx, pragma); err != nil {
			return fmt.Errorf("configure SQLite capture: %w", err)
		}
	}
	var pageSize, pages int64
	if err := conn.QueryRowContext(ctx, "PRAGMA main.page_size").Scan(&pageSize); err != nil {
		return fmt.Errorf("read SQLite page size: %w", err)
	}
	if err := conn.QueryRowContext(ctx, "PRAGMA main.page_count").Scan(&pages); err != nil {
		return fmt.Errorf("read SQLite page count: %w", err)
	}
	if pageSize <= 0 || pages <= 0 || pages > limit/pageSize {
		return errors.New("SQLite source exceeds capture limit or is empty")
	}
	// mode=ro protects the source. query_only would also forbid the write
	// to the distinct, precreated staging database.
	if _, err := conn.ExecContext(ctx, "VACUUM main INTO ?", dst); err != nil {
		return fmt.Errorf("capture SQLite image: %w", err)
	}
	return nil
}
