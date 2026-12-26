import test from 'node:test';
import assert from 'node:assert/strict';
import { DatabaseSync } from 'node:sqlite';
import type { Store } from '../worker/src/types.ts';
import { runRebaselineEnvelopeReplicaFixture } from './key-envelope-storage-fixture.ts';

for (const settle of [undefined, 'commit', 'abort', 'revoke'] as const)
  test(
    'private staged replica and lineage ' +
      (settle ?? 'freeze') +
      ' use immutable provider readback and exact authority fences',
    async () => {
      const db = new DatabaseSync(':memory:');
      db.exec('CREATE TABLE state(k TEXT PRIMARY KEY,v TEXT)');
      const store: Store = {
        atomic(fn) {
          db.exec('BEGIN IMMEDIATE');
          try {
            const r = fn(store);
            db.exec('COMMIT');
            return r;
          } catch (e) {
            db.exec('ROLLBACK');
            throw e;
          }
        },
        get(k) {
          const r = db.prepare('SELECT v FROM state WHERE k=?').get(k);
          return r ? JSON.parse(String(r.v)) : undefined;
        },
        put(k, v) {
          db.prepare('INSERT INTO state VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v').run(
            k,
            JSON.stringify(v)
          );
        },
        remove(k) {
          db.prepare('DELETE FROM state WHERE k=?').run(k);
        },
        list(prefix, limit = 1000) {
          return db
            .prepare('SELECT k,v FROM state WHERE k LIKE ? LIMIT ?')
            .all(prefix + '%', limit)
            .map((r) => [String(r.k), JSON.parse(String(r.v))]);
        }
      };
      try {
        assert.deepEqual(await runRebaselineEnvelopeReplicaFixture(store, settle), {
          passed: true,
          objects: 6
        });
      } finally {
        db.close();
      }
    }
  );
