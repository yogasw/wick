package coordinator

import (
	"context"
	"database/sql"
	"errors"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
)

// Spool stores a pending sealed snapshot and its acknowledged high watermark
// per source stream. Provision a separate persistent, protected SQLite DB
// with full sync and bounded disk, never included in backup or restore.
// No snapshot key, authorization, or plaintext SQLite image is stored here.
type Spool struct{ db *sql.DB }

func OpenSpool(ctx context.Context, db *sql.DB) (*Spool, error) {
	if db == nil {
		return nil, ErrUnavailable
	}
	_, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS main.wick_cp_publish_spool (
		workspace TEXT NOT NULL, dataset TEXT NOT NULL, source_node TEXT NOT NULL,
		generation INTEGER NOT NULL, key_version INTEGER NOT NULL, digest TEXT NOT NULL,
		ciphertext BLOB, PRIMARY KEY (workspace,dataset,source_node)
	) WITHOUT ROWID`)
	if err != nil {
		return nil, ErrUnavailable
	}
	return &Spool{db}, nil
}

// Save is atomic. An unacknowledged snapshot cannot be overwritten, even
// by a different digest for the same generation. The first generation is
// 1; afterward the same or the next acknowledged generation is enforced.
func (s *Spool) Save(ctx context.Context, p *Prepared) error {
	if s == nil || s.db == nil || p == nil || !validScope(p.intent.Scope) ||
		len(p.body) == 0 || len(p.body) > maxWireSize ||
		len(p.body) != p.intent.ByteLength || snapshot.Digest(p.body) != p.intent.Digest {
		return ErrInvalidBackup
	}
	v := p.intent.Scope
	row := s.db.QueryRowContext(ctx, `INSERT INTO main.wick_cp_publish_spool
		(workspace,dataset,source_node,generation,key_version,digest,ciphertext)
		SELECT ?,?,?,?,?,?,? WHERE ? = 1 OR EXISTS (
			SELECT 1 FROM main.wick_cp_publish_spool WHERE workspace=? AND dataset=? AND source_node=?
		)
		ON CONFLICT(workspace,dataset,source_node) DO UPDATE SET
			generation=excluded.generation,key_version=excluded.key_version,digest=excluded.digest,
			ciphertext=CASE WHEN generation=excluded.generation THEN ciphertext ELSE excluded.ciphertext END
		WHERE (generation=excluded.generation AND key_version=excluded.key_version AND digest=excluded.digest)
		  OR (ciphertext IS NULL AND generation+1=excluded.generation AND key_version<=excluded.key_version)
		RETURNING generation`,
		v.Workspace, v.Dataset, v.SourceNode, v.Generation, v.KeyVersion, p.intent.Digest, p.body,
		v.Generation, v.Workspace, v.Dataset, v.SourceNode)
	var saved uint64
	if err := row.Scan(&saved); errors.Is(err, sql.ErrNoRows) {
		return ErrStale
	} else if err != nil || saved != v.Generation {
		return ErrUnavailable
	}
	return nil
}

func (s *Spool) load(ctx context.Context, workspace, dataset, source string) (*Prepared, error) {
	if s == nil || s.db == nil || !validID(workspace) || dataset != "all" || !validID(source) {
		return nil, ErrInvalidBackup
	}
	scope := snapshot.Scope{Workspace: workspace, Dataset: dataset, SourceNode: source}
	var digest string
	var body []byte
	err := s.db.QueryRowContext(ctx, `SELECT generation,key_version,digest,
		CASE WHEN typeof(ciphertext) = 'blob' AND length(ciphertext) <= ? THEN ciphertext END
		FROM main.wick_cp_publish_spool WHERE workspace=? AND dataset=? AND source_node=?
		AND ciphertext IS NOT NULL`, maxWireSize, workspace, dataset, source).
		Scan(&scope.Generation, &scope.KeyVersion, &digest, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil || !validScope(scope) || len(body) == 0 || snapshot.Digest(body) != digest {
		clear(body)
		return nil, ErrUnavailable
	}
	return &Prepared{intent: Intent{Scope: scope, Actor: source, Digest: digest, ByteLength: len(body)}, body: body}, nil
}

// Deliver publishes at most one pending object using fresh backend authority.
// A failed or ambiguous publish leaves the exact bytes for retry. On confirmed
// success, drop the bytes only for that exact generation but retain the fence.
// The backend remains the authoritative publisher and must be idempotent.
func (s *Spool) Deliver(ctx context.Context, backend BackupBackend, workspace, dataset, source string) (bool, error) {
	p, err := s.load(ctx, workspace, dataset, source)
	if err != nil || p == nil {
		return false, err
	}
	defer p.Release()
	scope := p.intent.Scope
	if err := Publish(ctx, backend, p, scope.Generation-1); err != nil {
		return false, err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE main.wick_cp_publish_spool SET ciphertext=NULL
		WHERE workspace=? AND dataset=? AND source_node=? AND generation=? AND key_version=? AND digest=?`,
		workspace, dataset, source, scope.Generation, scope.KeyVersion, p.intent.Digest)
	if err != nil {
		return false, ErrUnavailable
	}
	return true, nil
}
