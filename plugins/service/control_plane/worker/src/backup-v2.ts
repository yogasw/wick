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
export interface BackupV2Summary { plainSize: number; tables: { name: string; rows: number; bytes: number; included: boolean; reason?: string }[]; nextRunAt?: number; restoreTest?: string; heads?: Record<string, string> }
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
    const heads = record!.key === d!.latest.key ? d!.summary?.heads : undefined
    return { status: 200, body: { ...record, ...(heads ? { heads } : {}), url, expiresAt: now + BACKUP_V2_PRESIGN_SECONDS * 1000 } }
  }
  return fail(404, 'not_found')
}

// Snapshot anchor: two-way heads (device → commit sha) the snapshot contains.
function parseHeads(v: unknown): Record<string, string> | null {
  if (!v || typeof v !== 'object' || Array.isArray(v)) return null
  const out: Record<string, string> = {}
  for (const [k, sha] of Object.entries(v as Record<string, unknown>).slice(0, 100)) if (DEVICE.test(k) && typeof sha === 'string' && SHA.test(sha)) out[k] = sha
  return Object.keys(out).length ? out : null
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
    ...(typeof s.restoreTest === 'string' ? { restoreTest: s.restoreTest.slice(0, 40) } : {}),
    ...(parseHeads(s.heads) ? { heads: parseHeads(s.heads)! } : {}) }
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

// ---- two-way sync: git-like commits ----
// A device uploads an immutable commit object to pending/<device>/<sha>.wbk
// (If-None-Match: *), then calls commit {sha256, parent}. Gate HEADs the
// object and moves the device head from parent to sha (compare-and-swap, one
// DO write); a parent that is not the head is a non-fast-forward. Only
// referenced commits are listed to peers; unreferenced pending objects older
// than a day are pruned (gc).
export interface ChangesCommit { sha256: string; parent: string; size: number; hlcFrom: string; hlcTo: string; at: number }
export interface ChangesUsageDay { day: string; up: number; down: number }
export interface ChangesDevice { device: string; head: string; commits: ChangesCommit[]; usage: ChangesUsageDay[] }
export type ChangesAction = 'presign-put' | 'commit' | 'list'
export const CHANGES_RETAINED = 5000
export const CHANGES_MAX_OBJECT = 256 * 1024 * 1024
export const CHANGES_PENDING_TTL = 86400_000
const CHANGES_LIST_LIMIT = 16 // node replies are capped at 16 KB; the node pages with `more`
const HLC = /^[0-9a-f]{13}\.[0-9a-f]{6}\.[a-zA-Z0-9_-]{1,64}$/u

export const changesPendingKey = (device: string, sha256: string) => `pending/${device}/${sha256}.wbk`

function mergeUsage(list: ChangesUsageDay[], v: unknown): ChangesUsageDay[] {
  const u = v as Record<string, unknown> | null
  if (!u || typeof u.day !== 'string' || !/^\d{4}-\d{2}-\d{2}$/u.test(u.day)) return list
  const up = num(u.up, 0, Number.MAX_SAFE_INTEGER), down = num(u.down, 0, Number.MAX_SAFE_INTEGER)
  if (up === null || down === null) return list
  return [...list.filter(d => d.day !== u.day), { day: u.day, up, down }].sort((a, b) => a.day.localeCompare(b.day)).slice(-30)
}

export async function changesNodeAction(action: ChangesAction, device: string, body: Record<string, unknown>, env: BackupV2Env,
  now: number, devices: Map<string, ChangesDevice>): Promise<BackupV2Result & { changes?: ChangesDevice; wakePeers?: boolean }> {
  if (!DEVICE.test(device)) fail(401, 'invalid_node')
  const config = requireConfig(env)
  const own: ChangesDevice = devices.get(device) ?? { device, head: '', commits: [], usage: [] }
  if (action === 'presign-put') {
    const sha256 = typeof body.sha256 === 'string' && SHA.test(body.sha256) ? body.sha256 : fail(400, 'changes_invalid_sha256')
    const size = num(body.size, 1, CHANGES_MAX_OBJECT) ?? fail(400, 'changes_invalid_size')
    const key = changesPendingKey(device, sha256!)
    const headers = { 'if-none-match': '*', 'x-amz-checksum-sha256': hexToB64(sha256!), 'x-amz-meta-sha256': sha256! }
    const url = await r2Presign(config, 'PUT', key, now, undefined, { ...headers, 'content-length': String(size) })
    return { status: 200, body: { key, url, headers, expiresAt: now + BACKUP_V2_PRESIGN_SECONDS * 1000 } }
  }
  if (action === 'commit') {
    const sha256 = typeof body.sha256 === 'string' && SHA.test(body.sha256) ? body.sha256 : fail(400, 'changes_invalid_sha256')
    const parent = body.parent === '' || typeof body.parent === 'string' && SHA.test(body.parent) ? body.parent as string : fail(400, 'changes_invalid_parent')
    const size = num(body.size, 1, CHANGES_MAX_OBJECT) ?? fail(400, 'changes_invalid_size')
    const hlcFrom = typeof body.hlcFrom === 'string' && HLC.test(body.hlcFrom) ? body.hlcFrom : fail(400, 'changes_invalid_hlc')
    const hlcTo = typeof body.hlcTo === 'string' && HLC.test(body.hlcTo) && body.hlcTo >= hlcFrom! ? body.hlcTo : fail(400, 'changes_invalid_hlc')
    if (own.head === sha256) return { status: 200, body: { head: own.head, committed: true } } // retried commit
    // Non-fast-forward is a normal answer (200) so the node can read Gate's head.
    if (parent !== own.head) return { status: 200, body: { error: 'changes_non_fast_forward', head: own.head, committed: false } }
    const head = await requireBucket(env).head(changesPendingKey(device, sha256!))
    if (!head) fail(409, 'changes_object_missing')
    if (head!.size !== size) fail(409, 'changes_size_mismatch')
    const stored = head!.checksums?.sha256 ? hex(head!.checksums.sha256) : head!.customMetadata?.sha256
    if (stored !== sha256) fail(409, stored ? 'changes_sha256_mismatch' : 'changes_sha256_unverifiable')
    const commits = [...own.commits, { sha256: sha256!, parent: parent!, size: size!, hlcFrom: hlcFrom!, hlcTo: hlcTo!, at: now }].slice(-CHANGES_RETAINED)
    return { status: 200, body: { head: sha256, committed: true }, changes: { ...own, head: sha256!, commits, usage: mergeUsage(own.usage, body.usage) }, wakePeers: true }
  }
  if (action === 'list') {
    const cursors = body.cursors && typeof body.cursors === 'object' && !Array.isArray(body.cursors) ? body.cursors as Record<string, unknown> : {}
    const items: { device: string; sha256: string; parent: string; size: number; url: string }[] = []
    const resync: string[] = []
    let more = false
    for (const d of [...devices.values()].sort((a, b) => a.device.localeCompare(b.device))) {
      if (d.device === device || !d.commits.length) continue
      const after = typeof cursors[d.device] === 'string' ? cursors[d.device] as string : ''
      let start = 0
      if (after) {
        const i = d.commits.findIndex(c => c.sha256 === after)
        if (i < 0) { resync.push(d.device); continue }
        start = i + 1
      } else if (d.commits[0]!.parent !== '') { resync.push(d.device); continue } // first commits were compacted
      for (const c of d.commits.slice(start)) {
        if (items.length >= CHANGES_LIST_LIMIT) { more = true; break }
        items.push({ device: d.device, sha256: c.sha256, parent: c.parent, size: c.size, url: await r2Presign(config, 'GET', changesPendingKey(d.device, c.sha256), now) })
      }
    }
    const usage = mergeUsage(own.usage, body.usage)
    const changed = JSON.stringify(usage) !== JSON.stringify(own.usage)
    return { status: 200, body: { items, resync, more }, ...(changed ? { changes: { ...own, usage } } : {}) }
  }
  return fail(404, 'not_found')
}

/** gc: delete pending objects no device head chain references, older than a day. */
export async function pruneChangesPending(env: BackupV2Env, devices: ChangesDevice[], now: number, options: { dryRun?: boolean } = {}): Promise<{ deleted: string[]; reason?: string }> {
  const bucket = env.BACKUP_BUCKET
  if (!bucket) return { deleted: [], reason: 'backup_v2_not_configured' }
  const referenced = new Set(devices.flatMap(d => d.commits.map(c => changesPendingKey(d.device, c.sha256))))
  const deleted: string[] = []
  let cursor: string | undefined
  for (let page = 0; page < 100; page++) {
    const res = await bucket.list({ prefix: 'pending/', cursor, limit: 1000 })
    for (const o of res.objects) if (!referenced.has(o.key) && now - o.uploaded.getTime() > CHANGES_PENDING_TTL) deleted.push(o.key)
    if (!res.truncated) { cursor = undefined; break }
    cursor = res.cursor
  }
  if (cursor) return { deleted: [], reason: 'changes_listing_truncated' }
  if (!options.dryRun) for (let i = 0; i < deleted.length; i += 1000) await bucket.delete(deleted.slice(i, i + 1000))
  return { deleted }
}

/** Owner view of two-way sync: head, commit count, last commit, data usage per device. */
export function changesOwnerStatus(devices: ChangesDevice[]) {
  return devices.map(d => ({ device: d.device, head: d.head, commits: d.commits.length, lastCommitAt: d.commits.at(-1)?.at ?? null, usage: d.usage.slice(-14) }))
}

// ---- Owner requests (Backup now / Check status) ----
// The owner stores one request per device and Gate wakes the node through
// the existing wake socket. The node fetches it with "intent" (device proof)
// and reports the outcome with "report". Never authorization for anything else.
export type BackupV2Intent = 'backup_v2_run' | 'backup_v2_status' | 'repair'
export interface BackupV2Request { id: string; intent: BackupV2Intent; force: boolean; requestedAt: number; deliveredAt: number | null; completedAt: number | null }
export interface BackupV2Report { requestId: string | null; intent: BackupV2Intent | null; state: string; reason: string | null; detail: string | null; verified: boolean; size: number | null; lastSuccessAt: number | null; lastCheckAt: number | null; reportedAt: number }
export const BACKUP_V2_REQUEST_COOLDOWN = 15_000
// An owner request the device has not fetched within this window is stale:
// Gate no longer delivers it and the owner view reports it as expired.
export const BACKUP_V2_REQUEST_TTL = 10 * 60_000
export const backupV2RequestPrefix = 'backup-v2-request:'
export const backupV2ReportPrefix = 'backup-v2-report:'
const REPORT_TEXT_MAX = 2000

export function newBackupV2Request(intent: BackupV2Intent, id: string, now: number, previous: BackupV2Request | null | undefined): BackupV2Request {
  if (previous && now - previous.requestedAt < BACKUP_V2_REQUEST_COOLDOWN) fail(429, 'backup_v2_request_cooldown')
  return { id, intent, force: intent !== 'backup_v2_status', requestedAt: now, deliveredAt: null, completedAt: null }
}

/** The request to hand the node on its next intent fetch, or null (none, already delivered, or expired). */
export function deliverableBackupV2Request(r: BackupV2Request | null | undefined, now: number): BackupV2Request | null {
  if (!r || r.deliveredAt !== null || r.completedAt !== null || now - r.requestedAt > BACKUP_V2_REQUEST_TTL) return null
  return r
}

/** Tolerant: unknown fields are ignored, text is bounded; only a missing state is refused. */
export function parseBackupV2Report(body: Record<string, unknown>, now: number): BackupV2Report {
  const text = (v: unknown) => typeof v === 'string' && v.trim() ? v.slice(0, REPORT_TEXT_MAX) : null
  const ms = (v: unknown) => typeof v === 'number' && Number.isSafeInteger(v) && v > 0 ? v : null
  const state = text(body.state)
  if (!state || state.length > 32) fail(400, 'backup_v2_report_state_missing')
  const intent = body.intent === 'backup_v2_run' || body.intent === 'backup_v2_status' || body.intent === 'repair' ? body.intent : null
  const requestId = typeof body.requestId === 'string' && /^[a-zA-Z0-9-]{1,64}$/.test(body.requestId) ? body.requestId : null
  return { requestId, intent, state: state!, reason: text(body.reason), detail: text(body.detail), verified: body.verified === true,
    size: typeof body.size === 'number' && Number.isSafeInteger(body.size) && body.size >= 0 ? body.size : null,
    lastSuccessAt: ms(body.lastSuccessAt), lastCheckAt: ms(body.lastCheckAt), reportedAt: now }
}
