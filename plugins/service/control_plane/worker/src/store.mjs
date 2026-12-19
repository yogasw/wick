// The registry stores JSON metadata in a SQLite-backed Durable Object.
// No await is allowed inside a transaction. Test doubles implement the
// same get/put/remove/list/atomic interface but are not deployed.
export class SQLiteStore {
  #storage

  constructor(storage) {
    this.#storage = storage
    storage.sql.exec(
      'CREATE TABLE IF NOT EXISTS registry (key TEXT PRIMARY KEY, value TEXT NOT NULL) WITHOUT ROWID',
    )
  }

  atomic(work) {
    return this.#storage.transactionSync(() => work(this))
  }

  get(key) {
    const [row] = this.#storage.sql.exec('SELECT value FROM registry WHERE key = ?', key).toArray()
    return row ? JSON.parse(row.value) : undefined
  }

  put(key, value) {
    this.#storage.sql.exec(
      'INSERT INTO registry (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value',
      key, JSON.stringify(value),
    )
  }

  remove(key) {
    this.#storage.sql.exec('DELETE FROM registry WHERE key = ?', key)
  }

  list(prefix, limit = 1000) {
    // Prefixes and record identifiers are ASCII. The bound forms an index
    // range rather than evaluating a wildcard on each record.
    const upper = prefix.slice(0, -1) + String.fromCharCode(prefix.charCodeAt(prefix.length - 1) + 1)
    return this.#storage.sql.exec(
      'SELECT key, value FROM registry WHERE key >= ? AND key < ? ORDER BY key LIMIT ?',
      prefix, upper, limit,
    ).toArray().map((row) => [row.key, JSON.parse(row.value)])
  }
}
