package coordinator

import (
	"context"
	"database/sql"
	"errors"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
)

// Archive is a quarantine catalog, not Wick's application database. The
// caller provisions a dedicated protected SQLite DB, owns its lifecycle and
// limits how many receiver streams may use it. It stores no plaintext image.
type Archive struct {
	db *sql.DB
}

type archiveTuple struct {
	scope    snapshot.Scope
	receiver string
}

func OpenArchive(ctx context.Context, db *sql.DB) (*Archive, error) {
	if db == nil {
		return nil, ErrUnavailable
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS wick_cp_restore_archive (
		workspace TEXT NOT NULL, dataset TEXT NOT NULL, source_node TEXT NOT NULL,
		receiver TEXT NOT NULL, generation INTEGER NOT NULL, key_version INTEGER NOT NULL,
		digest TEXT NOT NULL, ciphertext BLOB NOT NULL,
		PRIMARY KEY (workspace,dataset,source_node,receiver)
	) WITHOUT ROWID`); err != nil {
		return nil, err
	}
	return &Archive{db: db}, nil
}

func (t archiveTuple) args() []any {
	return []any{t.scope.Workspace, t.scope.Dataset, t.scope.SourceNode, t.receiver}
}

func (a *Archive) cursor(ctx context.Context, tuple archiveTuple) (*snapshot.Cursor, error) {
	cursor := snapshot.Cursor{Scope: tuple.scope}
	err := a.db.QueryRowContext(ctx, `SELECT generation,key_version,digest FROM wick_cp_restore_archive
		WHERE workspace=? AND dataset=? AND source_node=? AND receiver=?`, tuple.args()...).
		Scan(&cursor.Scope.Generation, &cursor.Scope.KeyVersion, &cursor.Digest)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &cursor, nil
}

func (a *Archive) commit(ctx context.Context, tuple archiveTuple, previous *snapshot.Cursor, next snapshot.Cursor, ciphertext []byte) error {
	var result sql.Result
	var err error
	if previous == nil {
		args := append(tuple.args(), next.Scope.Generation, next.Scope.KeyVersion, next.Digest, ciphertext)
		result, err = a.db.ExecContext(ctx, `INSERT INTO wick_cp_restore_archive
			(workspace,dataset,source_node,receiver,generation,key_version,digest,ciphertext)
			VALUES (?,?,?,?,?,?,?,?) ON CONFLICT(workspace,dataset,source_node,receiver) DO NOTHING`, args...)
	} else {
		args := append([]any{next.Scope.Generation, next.Scope.KeyVersion, next.Digest, ciphertext}, tuple.args()...)
		args = append(args, previous.Scope.Generation, previous.Scope.KeyVersion, previous.Digest)
		result, err = a.db.ExecContext(ctx, `UPDATE wick_cp_restore_archive SET
			generation=?,key_version=?,digest=?,ciphertext=?
			WHERE workspace=? AND dataset=? AND source_node=? AND receiver=?
			AND generation=? AND key_version=? AND digest=?`, args...)
	}
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows != 1 {
		return ErrStale
	}
	return nil
}
