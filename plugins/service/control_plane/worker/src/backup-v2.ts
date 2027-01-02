// Backup v2 (logical per-table backup, direct to R2). Gate never carries the
// object bytes: it presigns one R2 S3 request per object with a bucket-scoped
// token from Worker secrets, verifies the upload through the R2 binding and
// records the verified backup in the owner Registry DO (one write).
// Design: artifacts/control-plane-backup-v2-design.md.

export interface BackupV2Env {
  R2_BACKUP_ACCESS_KEY_ID?: string
  R2_BACKUP_SECRET_ACCESS_KEY?: string
  R2_ACCOUNT_ID?: string
  R2_BACKUP_BUCKET?: string
  BACKUP_BUCKET?: BackupV2Bucket
  BACKUP_V2_PRUNE_ENABLED?: string
}

// Structural subset of R2Bucket used here (tests pass a fake).
export interface BackupV2Object { key: string; size: number; uploaded: Date; customMetadata?: Record<string, string>; checksums?: { sha256?: ArrayBuffer } }
export interface BackupV2Bucket {
  head(key: string): Promise<BackupV2Object | null>
  list(options: { prefix: string; cursor?: string; limit?: number }): Promise<{ objects: BackupV2Object[]; truncated: boolean; cursor?: string }>
  delete(keys: string | string[]): Promise<void>
  createMultipartUpload(key: string, options?: { customMetadata?: Record<string, string> }): Promise<{ uploadId: string }>
  resumeMultipartUpload(key: string, uploadId: string): { complete(parts: { partNumber: number; etag: string }[]): Promise<unknown>; abort(): Promise<void> }
}

export const BACKUP_V2_PART_SIZE = 64 * 1024 * 1024
export const BACKUP_V2_MAX_OBJECT = 2 * 1024 * 1024 * 1024
export const BACKUP_V2_PRESIGN_SECONDS = 600
const HISTORY = 64
const SHA = /^[a-f0-9]{64}$/u
const DEVICE = /^[a-zA-Z0-9_-]{1,64}$/u

export class BackupV2Error extends Error {
  readonly status: number
  readonly code: string
  constructor(status: number, code: string) { super(code); this.status = status; this.code = code }
}
const fail = (status: number, code: string): never => { throw new BackupV2Error(status, code) }

export interface BackupV2Record { key: string; sha256: string; size: number; verifiedAt: number; verified: true }
export interface BackupV2Summary { plainSize: number; tables: { name: string; rows: number; bytes: number; included: boolean; reason?: string }[]; nextRunAt?: number; restoreTest?: string }
export interface BackupV2Device { device: string; latest: BackupV2Record; summary: BackupV2Summary | null; history: BackupV2Record[] }

export interface BackupV2Config { accessKeyId: string; secretAccessKey: string; accountId: string; bucket: string }

/** Secrets present → config, else the names that are missing. */
export function backupV2Config(env: BackupV2Env): BackupV2Config | { missing: string[] } {
  const missing = (['R2_BACKUP_ACCESS_KEY_ID', 'R2_BACKUP_SECRET_ACCESS_KEY', 'R2_ACCOUNT_ID'] as const).filter(k => !env[k]?.trim())
  if (missing.length) return { missing }
  const bucket = env.R2_BACKUP_BUCKET?.trim() || 'wick-agent'
  if (!/^[a-z0-9][a-z0-9-]{1,62}$/u.test(bucket) || !/^[a-f0-9]{32}$/u.test(env.R2_ACCOUNT_ID!.trim())) return { missing: ['valid R2_ACCOUNT_ID/R2_BACKUP_BUCKET'] }
  return { accessKeyId: env.R2_BACKUP_ACCESS_KEY_ID!.trim(), secretAccessKey: env.R2_BACKUP_SECRET_ACCESS_KEY!.trim(), accountId: env.R2_ACCOUNT_ID!.trim(), bucket }
}

function requireConfig(env: BackupV2Env): BackupV2Config {
  const c = backupV2Config(env)
  if ('missing' in c) fail(503, 'backup_v2_not_configured')
  return c as BackupV2Config
}
function requireBucket(env: BackupV2Env): BackupV2Bucket {
  const b = env.BACKUP_BUCKET
  if (!b || typeof b.head !== 'function') fail(503, 'backup_v2_not_configured')
  return b!
}

// ---- AWS SigV4 query presign (WebCrypto only) ----
const enc = new TextEncoder()
const hex = (b: ArrayBuffer | Uint8Array) => [...new Uint8Array(b)].map(x => x.toString(16).padStart(2, '0')).join('')
async function sha256Hex(s: string): Promise<string> { return hex(await crypto.subtle.digest('SHA-256', enc.encode(s))) }
async function hmac(key: ArrayBuffer | Uint8Array, data: string): Promise<ArrayBuffer> {
  const k = await crypto.subtle.importKey('raw', key, { name: 'HMAC', hash: 'SHA-256' }, false, ['sign'])
  return crypto.subtle.sign('HMAC', k, enc.encode(data))
}
/** RFC 3986 encoding as SigV4 requires; "/" kept for object paths. */
export function awsEncode(s: string, keepSlash = false): string {
  return [...enc.encode(s)].map(b => {
    const c = String.fromCharCode(b)
    return /[A-Za-z0-9\-._~]/u.test(c) || keepSlash && c === '/' ? c : '%' + b.toString(16).toUpperCase().padStart(2, '0')
  }).join('')
}

export interface PresignInput {
  method: 'GET' | 'PUT' | 'HEAD'; host: string; path: string; region: string
  accessKeyId: string; secretAccessKey: string; amzDate: string; expires: number
  query?: Record<string, string>; headers?: Record<string, string>
}

export async function presignV4(p: PresignInput): Promise<string> {
  const date = p.amzDate.slice(0, 8)
  const scope = `${date}/${p.region}/s3/aws4_request`
  const headers: Record<string, string> = { host: p.host }
  for (const [k, v] of Object.entries(p.headers ?? {})) headers[k.toLowerCase()] = v.trim()
  const names = Object.keys(headers).sort()
  const query: Record<string, string> = {
    ...(p.query ?? {}),
    'X-Amz-Algorithm': 'AWS4-HMAC-SHA256',
    'X-Amz-Credential': `${p.accessKeyId}/${scope}`,
    'X-Amz-Date': p.amzDate,
    'X-Amz-Expires': String(p.expires),
    'X-Amz-SignedHeaders': names.join(';'),
  }
  const qs = Object.keys(query).sort().map(k => awsEncode(k) + '=' + awsEncode(query[k]!)).join('&')
  const canonical = [p.method, awsEncode(p.path, true), qs, names.map(n => `${n}:${headers[n]}\n`).join(''), names.join(';'), 'UNSIGNED-PAYLOAD'].join('\n')
  const toSign = ['AWS4-HMAC-SHA256', p.amzDate, scope, await sha256Hex(canonical)].join('\n')
  let key = await hmac(enc.encode('AWS4' + p.secretAccessKey), date)
  for (const part of [p.region, 's3', 'aws4_request']) key = await hmac(key, part)
  const signature = hex(await hmac(key, toSign))
  return `https://${p.host}${awsEncode(p.path, true)}?${qs}&X-Amz-Signature=${signature}`
}

export const amzDate = (ms: number) => new Date(ms).toISOString().replace(/[-:]/gu, '').replace(/\.\d{3}/u, '')

function r2Presign(c: BackupV2Config, method: 'GET' | 'PUT', key: string, now: number, query?: Record<string, string>, headers?: Record<string, string>) {
  return presignV4({ method, host: `${c.accountId}.r2.cloudflarestorage.com`, path: `/${c.bucket}/${key}`, region: 'auto',
    accessKeyId: c.accessKeyId, secretAccessKey: c.secretAccessKey, amzDate: amzDate(now), expires: BACKUP_V2_PRESIGN_SECONDS, query, headers })
}

// ---- keys ----
export function backupV2Key(device: string, createdAt: number, sha256: string): string {
  const d = new Date(createdAt).toISOString()
  return `backups/${device}/${d.slice(0, 10)}/${d.slice(11, 19).replace(/:/gu, '')}-${sha256}.wbk`
}
const KEY = /^backups\/([a-zA-Z0-9_-]{1,64})\/(\d{4}-\d{2}-\d{2})\/(\d{6})-([a-f0-9]{64})\.wbk$/u
export function parseBackupV2Key(key: string): { device: string; day: string; sha256: string } | null {
  const m = KEY.exec(key)
  return m ? { device: m[1]!, day: m[2]!, sha256: m[4]! } : null
}
const b64ToHex = (b: string) => hex(Uint8Array.from(atob(b), c => c.charCodeAt(0)))
const hexToB64 = (h: string) => btoa(String.fromCharCode(...(h.match(/../gu) ?? []).map(x => parseInt(x, 16))))

function num(v: unknown, min: number, max: number): number | null {
  return typeof v === 'number' && Number.isSafeInteger(v) && v >= min && v <= max ? v : null
}

// ---- node actions ----
export type BackupV2Action = 'presign-put' | 'complete' | 'presign-get' | 'latest'
export interface BackupV2Result { status: number; body: unknown; record?: BackupV2Device }

export async function backupV2NodeAction(action: BackupV2Action, device: string, body: Record<string, unknown>, env: BackupV2Env,
  now: number, devices: Map<string, BackupV2Device>): Promise<BackupV2Result> {
  if (!DEVICE.test(device)) fail(401, 'invalid_node')
  if (action === 'latest') {
    return { status: 200, body: { devices: [...devices.values()].map(d => ({ device: d.device, latest: d.latest, summary: d.summary })) } }
  }
  const config = requireConfig(env)
  if (action === 'presign-put') {
    const sha256 = typeof body.sha256 === 'string' && SHA.test(body.sha256) ? body.sha256 : fail(400, 'backup_v2_invalid_sha256')
    const size = num(body.size, 1, BACKUP_V2_MAX_OBJECT) ?? fail(400, 'backup_v2_invalid_size')
    const createdAt = num(body.createdAt, now - 3600_000, now + 300_000) ?? fail(400, 'backup_v2_invalid_created_at')
    const key = backupV2Key(device, createdAt, sha256)
    const expiresAt = now + BACKUP_V2_PRESIGN_SECONDS * 1000
    const parts = Math.ceil(size / BACKUP_V2_PART_SIZE)
    if (parts <= 1) {
      const headers = { 'x-amz-checksum-sha256': hexToB64(sha256), 'x-amz-meta-sha256': sha256 }
      const url = await r2Presign(config, 'PUT', key, now, undefined, { ...headers, 'content-length': String(size) })
      return { status: 200, body: { key, url, headers, expiresAt } }
    }
    const partSha = Array.isArray(body.partSha256) && body.partSha256.length === parts && body.partSha256.every(s => typeof s === 'string' && SHA.test(s))
      ? body.partSha256 as string[] : fail(400, 'backup_v2_invalid_part_sha256')
    const bucket = requireBucket(env)
    const { uploadId } = await bucket.createMultipartUpload(key, { customMetadata: { sha256 } })
    const out = []
    for (let i = 0; i < parts; i++) {
      const length = i < parts - 1 ? BACKUP_V2_PART_SIZE : size - BACKUP_V2_PART_SIZE * (parts - 1)
      out.push({ number: i + 1, sha256: partSha[i], url: await r2Presign(config, 'PUT', key, now, { partNumber: String(i + 1), uploadId },
        { 'x-amz-checksum-sha256': hexToB64(partSha[i]!), 'content-length': String(length) }) })
    }
    return { status: 200, body: { key, uploadId, parts: out, expiresAt } }
  }
  if (action === 'complete') {
    const key = typeof body.key === 'string' ? body.key : ''
    const parsed = parseBackupV2Key(key)
    if (!parsed || parsed.device !== device) fail(400, 'backup_v2_invalid_key')
    const sha256 = body.sha256 === parsed!.sha256 ? parsed!.sha256 : fail(400, 'backup_v2_sha256_key_mismatch')
    const size = num(body.size, 1, BACKUP_V2_MAX_OBJECT) ?? fail(400, 'backup_v2_invalid_size')
    const bucket = requireBucket(env)
    if (typeof body.uploadId === 'string' && body.uploadId) {
      const parts = Array.isArray(body.parts) ? body.parts as { number?: unknown; etag?: unknown }[] : []
      if (!parts.length || parts.some((p, i) => p.number !== i + 1 || typeof p.etag !== 'string' || !p.etag)) fail(400, 'backup_v2_invalid_parts')
      await bucket.resumeMultipartUpload(key, body.uploadId).complete(parts.map(p => ({ partNumber: p.number as number, etag: p.etag as string })))
    }
    const head = await bucket.head(key)
    if (!head) fail(409, 'backup_v2_object_missing')
    if (head!.size !== size) fail(409, 'backup_v2_size_mismatch')
    const stored = head!.checksums?.sha256 ? hex(head!.checksums.sha256) : head!.customMetadata?.sha256
    if (stored !== sha256) fail(409, stored ? 'backup_v2_sha256_mismatch' : 'backup_v2_sha256_unverifiable')
    const record: BackupV2Record = { key, sha256, size, verifiedAt: now, verified: true }
    const prev = devices.get(device)
    const summary = parseSummary(body.summary)
    const next: BackupV2Device = { device, latest: record, summary, history: [record, ...(prev?.history ?? []).filter(r => r.key !== key)].slice(0, HISTORY) }
    return { status: 200, body: { backup: record }, record: next }
  }
  if (action === 'presign-get') {
    // Restore on a new server: that device is paired in the same workspace
    // but has a new id, so it may name the device whose backup it restores.
    const from = typeof body.device === 'string' && body.device ? body.device : device
    const d = devices.get(from) ?? fail(404, 'backup_v2_no_verified_backup')
    const wanted = typeof body.key === 'string' && body.key ? body.key : d!.latest.key
    const record = d!.history.find(r => r.key === wanted) ?? fail(404, 'backup_v2_unknown_key')
    const url = await r2Presign(config, 'GET', record!.key, now)
    return { status: 200, body: { ...record, url, expiresAt: now + BACKUP_V2_PRESIGN_SECONDS * 1000 } }
  }
  return fail(404, 'not_found')
}

function parseSummary(v: unknown): BackupV2Summary | null {
  if (!v || typeof v !== 'object') return null
  const s = v as Record<string, unknown>
  const tables = Array.isArray(s.tables) ? s.tables.slice(0, 500).flatMap(t => {
    const r = t as Record<string, unknown>
    if (!r || typeof r.name !== 'string' || !/^[\w$-]{1,128}$/u.test(r.name)) return []
    return [{ name: r.name, rows: num(r.rows, -1, Number.MAX_SAFE_INTEGER) ?? -1, bytes: num(r.bytes, -1, Number.MAX_SAFE_INTEGER) ?? -1,
      included: r.included === true, ...(typeof r.reason === 'string' ? { reason: r.reason.slice(0, 40) } : {}) }]
  }) : []
  return { plainSize: num(s.plainSize, 0, Number.MAX_SAFE_INTEGER) ?? 0, tables,
    ...(num(s.nextRunAt, 0, Number.MAX_SAFE_INTEGER) !== null ? { nextRunAt: s.nextRunAt as number } : {}),
    ...(typeof s.restoreTest === 'string' ? { restoreTest: s.restoreTest.slice(0, 40) } : {}) }
}

/** Owner dashboard view: configured flag (missing secret names only) + per-device records. */
export function backupV2OwnerStatus(env: BackupV2Env, devices: BackupV2Device[]) {
  const c = backupV2Config(env)
  return { configured: !('missing' in c) && Boolean(env.BACKUP_BUCKET), ...('missing' in c ? { missing: c.missing } : {}),
    ...(!env.BACKUP_BUCKET ? { reason: 'bucket_binding_missing' } : {}), devices }
}

// ---- retention ----
/** Keys to delete: keep everything for 24 h, the newest per day for 30 days, then the newest per month. */
export function backupV2RetentionDeletes(objects: { key: string; uploaded: number }[], now: number): string[] {
  const keep = new Set<string>()
  const seenDay = new Set<string>(), seenMonth = new Set<string>()
  const sorted = [...objects].sort((a, b) => b.uploaded - a.uploaded)
  if (sorted[0]) keep.add(sorted[0].key)
  for (const o of sorted) {
    const age = now - o.uploaded
    const iso = new Date(o.uploaded).toISOString()
    if (age < 86400_000) keep.add(o.key)
    else if (age < 30 * 86400_000) { if (!seenDay.has(iso.slice(0, 10))) { seenDay.add(iso.slice(0, 10)); keep.add(o.key) } }
    else if (!seenMonth.has(iso.slice(0, 7))) { seenMonth.add(iso.slice(0, 7)); keep.add(o.key) }
  }
  return sorted.filter(o => !keep.has(o.key)).map(o => o.key)
}

/** Prune backups/ per device. Dry run by default; callable from the Registry alarm. */
export async function pruneBackupsV2(env: BackupV2Env, now: number, options: { dryRun?: boolean } = {}): Promise<{ deleted: string[]; reason?: string }> {
  const bucket = env.BACKUP_BUCKET
  if (!bucket) return { deleted: [], reason: 'backup_v2_not_configured' }
  const byDevice = new Map<string, { key: string; uploaded: number }[]>()
  let cursor: string | undefined
  for (let page = 0; page < 100; page++) {
    const res = await bucket.list({ prefix: 'backups/', cursor, limit: 1000 })
    for (const o of res.objects) {
      const p = parseBackupV2Key(o.key)
      if (!p) continue
      const list = byDevice.get(p.device) ?? []
      list.push({ key: o.key, uploaded: o.uploaded.getTime() })
      byDevice.set(p.device, list)
    }
    if (!res.truncated) { cursor = undefined; break }
    cursor = res.cursor
  }
  if (cursor) return { deleted: [], reason: 'backup_v2_listing_truncated' }
  const deleted = [...byDevice.values()].flatMap(list => backupV2RetentionDeletes(list, now))
  if (!options.dryRun) for (let i = 0; i < deleted.length; i += 1000) await bucket.delete(deleted.slice(i, i + 1000))
  return { deleted }
}

export { b64ToHex as backupV2Base64ToHex }

// ---- two-way sync: append-only change batches ----
// changes/<device>/<seq>.wbk. Gate issues seq (one DO write), presigns a
// single PUT with If-None-Match: * so a seq is written once, verifies the
// object on complete and lists committed batches of other devices.
export interface ChangesEntry { seq: number; sha256: string; size: number; at: number }
export interface ChangesDevice { device: string; allocated: number; committed: ChangesEntry[] }
export type ChangesAction = 'presign-put' | 'complete' | 'list'
export const CHANGES_RETAINED = 5000
export const CHANGES_MAX_OBJECT = 256 * 1024 * 1024
const CHANGES_LIST_LIMIT = 16 // node replies are capped at 16 KB; the node pages with `more`

export const changesKey = (device: string, seq: number) => `changes/${device}/${seq}.wbk`

export async function changesNodeAction(action: ChangesAction, device: string, body: Record<string, unknown>, env: BackupV2Env,
  now: number, devices: Map<string, ChangesDevice>): Promise<BackupV2Result & { changes?: ChangesDevice }> {
  if (!DEVICE.test(device)) fail(401, 'invalid_node')
  const config = requireConfig(env)
  const own: ChangesDevice = devices.get(device) ?? { device, allocated: 0, committed: [] }
  if (action === 'presign-put') {
    const sha256 = typeof body.sha256 === 'string' && SHA.test(body.sha256) ? body.sha256 : fail(400, 'changes_invalid_sha256')
    const size = num(body.size, 1, CHANGES_MAX_OBJECT) ?? fail(400, 'changes_invalid_size')
    const seq = own.allocated + 1
    const key = changesKey(device, seq)
    const headers = { 'if-none-match': '*', 'x-amz-checksum-sha256': hexToB64(sha256), 'x-amz-meta-sha256': sha256 }
    const url = await r2Presign(config, 'PUT', key, now, undefined, { ...headers, 'content-length': String(size) })
    return { status: 200, body: { seq, key, url, headers, expiresAt: now + BACKUP_V2_PRESIGN_SECONDS * 1000 }, changes: { ...own, allocated: seq } }
  }
  if (action === 'complete') {
    const seq = num(body.seq, 1, own.allocated) ?? fail(400, 'changes_unknown_seq')
    if (body.key !== changesKey(device, seq!)) fail(400, 'changes_invalid_key')
    const sha256 = typeof body.sha256 === 'string' && SHA.test(body.sha256) ? body.sha256 : fail(400, 'changes_invalid_sha256')
    const size = num(body.size, 1, CHANGES_MAX_OBJECT) ?? fail(400, 'changes_invalid_size')
    if (own.committed.some(e => e.seq === seq)) return { status: 200, body: { seq, committed: true } }
    const head = await requireBucket(env).head(changesKey(device, seq!))
    if (!head) fail(409, 'changes_object_missing')
    if (head!.size !== size) fail(409, 'changes_size_mismatch')
    const stored = head!.checksums?.sha256 ? hex(head!.checksums.sha256) : head!.customMetadata?.sha256
    if (stored !== sha256) fail(409, stored ? 'changes_sha256_mismatch' : 'changes_sha256_unverifiable')
    const committed = [...own.committed, { seq: seq!, sha256: sha256!, size: size!, at: now }].sort((a, b) => a.seq - b.seq).slice(-CHANGES_RETAINED)
    return { status: 200, body: { seq, committed: true }, changes: { ...own, committed } }
  }
  if (action === 'list') {
    const cursors = body.cursors && typeof body.cursors === 'object' && !Array.isArray(body.cursors) ? body.cursors as Record<string, unknown> : {}
    const items: { device: string; seq: number; sha256: string; size: number; url: string }[] = []
    const resync: string[] = []
    for (const d of [...devices.values()].sort((a, b) => a.device.localeCompare(b.device))) {
      if (d.device === device || !d.committed.length) continue
      const after = num(cursors[d.device], 0, Number.MAX_SAFE_INTEGER) ?? 0
      // A peer behind the retained window must restore a snapshot first.
      if (d.committed[0]!.seq > after + 1 && d.allocated > after) resync.push(d.device)
      for (const e of d.committed) {
        if (e.seq <= after || items.length >= CHANGES_LIST_LIMIT) continue
        items.push({ device: d.device, seq: e.seq, sha256: e.sha256, size: e.size, url: await r2Presign(config, 'GET', changesKey(d.device, e.seq), now) })
      }
    }
    return { status: 200, body: { items, resync, more: items.length >= CHANGES_LIST_LIMIT } }
  }
  return fail(404, 'not_found')
}
