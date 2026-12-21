// The registry stores JSON metadata in a SQLite-backed Durable Object.
// No await is allowed inside a transaction. Test doubles implement the
// same get/put/remove/list/atomic interface but are not deployed.
import type { Store } from './types.ts'

type RegistryRow = { key: string, value: string }

export class SQLiteStore implements Store {
  #storage: DurableObjectStorage

  constructor(storage: DurableObjectStorage) {
    this.#storage = storage
    storage.sql.exec(
      'CREATE TABLE IF NOT EXISTS registry (key TEXT PRIMARY KEY, value TEXT NOT NULL) WITHOUT ROWID',
    )
  }

  atomic<T>(work: (tx: Store) => T): T {
    return this.#storage.transactionSync(() => work(this))
  }

  get<T = unknown>(key: string): T | undefined {
    const [row] = this.#storage.sql.exec<Pick<RegistryRow, 'value'>>('SELECT value FROM registry WHERE key = ?', key).toArray()
    return row ? JSON.parse(row.value) as T : undefined
  }

  put(key: string, value: unknown): void {
    this.#storage.sql.exec(
      'INSERT INTO registry (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value',
      key, JSON.stringify(value),
    )
  }

  remove(key: string): void {
    this.#storage.sql.exec('DELETE FROM registry WHERE key = ?', key)
  }

  list<T = unknown>(prefix: string, limit = 1000): [string, T][] {
    // Prefixes and record identifiers are ASCII. The bound forms an index
    // range rather than evaluating a wildcard on each record.
    const upper = prefix.slice(0, -1) + String.fromCharCode(prefix.charCodeAt(prefix.length - 1) + 1)
    return this.#storage.sql.exec<RegistryRow>(
      'SELECT key, value FROM registry WHERE key >= ? AND key < ? ORDER BY key LIMIT ?',
      prefix, upper, limit,
    ).toArray().map((row): [string, T] => [row.key, JSON.parse(row.value) as T])
  }
}
