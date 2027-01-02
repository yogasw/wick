import assert from 'node:assert/strict'
import { test } from 'node:test'
import {
  BACKUP_V2_PART_SIZE, BackupV2Error, backupV2Config, backupV2Key, backupV2NodeAction, backupV2OwnerStatus,
  backupV2RetentionDeletes, changesNodeAction, changesOwnerStatus, changesPendingKey, pruneChangesPending, parseBackupV2Key, presignV4, pruneBackupsV2, type ChangesDevice,
  type BackupV2Bucket, type BackupV2Device, type BackupV2Env, type BackupV2Object,
} from '../src/backup-v2.ts'

const SHA = 'a'.repeat(64)
const SHA_B64 = Buffer.from(SHA, 'hex').toString('base64')
const NOW = Date.UTC(2027, 0, 2, 10, 20, 30)

function fakeBucket(objects = new Map<string, BackupV2Object>()) {
  const deleted: string[] = []
  const bucket: BackupV2Bucket = {
    async head(key) { return objects.get(key) ?? null },
    async list({ prefix }) { return { objects: [...objects.values()].filter(o => o.key.startsWith(prefix)), truncated: false } },
    async delete(keys) { for (const k of [keys].flat()) { deleted.push(k); objects.delete(k) } },
    async createMultipartUpload() { return { uploadId: 'up-1' } },
    resumeMultipartUpload() { return { async complete() { return {} }, async abort() {} } },
  }
  return { bucket, objects, deleted }
}

const env = (bucket?: BackupV2Bucket): BackupV2Env => ({
  R2_BACKUP_ACCESS_KEY_ID: 'AKIDEXAMPLE', R2_BACKUP_SECRET_ACCESS_KEY: 'secret-example', R2_ACCOUNT_ID: '0'.repeat(32), BACKUP_BUCKET: bucket,
})

async function rejectsCode(p: Promise<unknown>, code: string) {
  await assert.rejects(p, (e: unknown) => e instanceof BackupV2Error && e.code === code)
}

// Regression for the SigV4 query presign. The same code reproduced the
// documented AWS S3 presigned-URL example signature when it was written.
test('SigV4 query presign is stable and canonical', async () => {
  const input = { method: 'GET' as const, host: 'examplebucket.s3.amazonaws.com', path: '/test.txt', region: 'us-east-1',
    accessKeyId: 'EXAMPLEACCESSKEYID', secretAccessKey: 'example-secret-key', amzDate: '20130524T000000Z', expires: 86400 }
  const url = await presignV4(input)
  assert.match(url, /X-Amz-Signature=e54bfe9cb3ffc827775d242add9512a8c271057c54aa79500e87f2ad4a6dfd66$/)
  assert.match(url, /X-Amz-Credential=EXAMPLEACCESSKEYID%2F20130524%2Fus-east-1%2Fs3%2Faws4_request&X-Amz-Date=20130524T000000Z&X-Amz-Expires=86400&X-Amz-SignedHeaders=host&/)
  assert.notEqual(await presignV4({ ...input, secretAccessKey: 'other' }), url)
})

test('missing secrets return backup_v2_not_configured', async () => {
  assert.deepEqual(backupV2Config({}), { missing: ['R2_BACKUP_ACCESS_KEY_ID', 'R2_BACKUP_SECRET_ACCESS_KEY', 'R2_ACCOUNT_ID'] })
  await rejectsCode(backupV2NodeAction('presign-put', 'node-a', { sha256: SHA, size: 10, createdAt: NOW }, {}, NOW, new Map()), 'backup_v2_not_configured')
  await rejectsCode(backupV2NodeAction('complete', 'node-a', {}, { ...env(), BACKUP_BUCKET: undefined }, NOW, new Map()), 'backup_v2_invalid_key')
  const status = backupV2OwnerStatus({}, [])
  assert.equal(status.configured, false)
  assert.ok(status.missing?.includes('R2_ACCOUNT_ID'))
})

test('presign-put: one key, PUT only, 10 minutes, size and sha256 bound', async () => {
  const r = await backupV2NodeAction('presign-put', 'node-a', { sha256: SHA, size: 1234, createdAt: NOW }, env(), NOW, new Map())
  const body = r.body as { key: string; url: string; headers: Record<string, string>; expiresAt: number }
  assert.equal(body.key, `backups/node-a/2027-01-02/102030-${SHA}.wbk`)
  assert.equal(body.key, backupV2Key('node-a', NOW, SHA))
  assert.deepEqual(parseBackupV2Key(body.key), { device: 'node-a', day: '2027-01-02', sha256: SHA })
  const u = new URL(body.url)
  assert.equal(u.host, '0'.repeat(32) + '.r2.cloudflarestorage.com')
  assert.equal(u.pathname, `/wick-agent/${body.key}`)
  assert.equal(u.searchParams.get('X-Amz-Expires'), '600')
  assert.equal(u.searchParams.get('X-Amz-SignedHeaders'), 'content-length;host;x-amz-checksum-sha256;x-amz-meta-sha256')
  assert.deepEqual(body.headers, { 'x-amz-checksum-sha256': SHA_B64, 'x-amz-meta-sha256': SHA })
  assert.equal(body.expiresAt, NOW + 600_000)
  await rejectsCode(backupV2NodeAction('presign-put', 'node-a', { sha256: 'bad', size: 1, createdAt: NOW }, env(), NOW, new Map()), 'backup_v2_invalid_sha256')
  await rejectsCode(backupV2NodeAction('presign-put', 'node-a', { sha256: SHA, size: 1, createdAt: NOW - 86400_000 }, env(), NOW, new Map()), 'backup_v2_invalid_created_at')
})

test('presign-put above 64 MB uses multipart with one presigned URL per part', async () => {
  const { bucket } = fakeBucket()
  const size = BACKUP_V2_PART_SIZE * 2 + 5
  await rejectsCode(backupV2NodeAction('presign-put', 'node-a', { sha256: SHA, size, createdAt: NOW }, env(bucket), NOW, new Map()), 'backup_v2_invalid_part_sha256')
  const r = await backupV2NodeAction('presign-put', 'node-a', { sha256: SHA, size, createdAt: NOW, partSha256: [SHA, SHA, SHA] }, env(bucket), NOW, new Map())
  const body = r.body as { uploadId: string; parts: { number: number; url: string }[] }
  assert.equal(body.uploadId, 'up-1')
  assert.deepEqual(body.parts.map(p => new URL(p.url).searchParams.get('partNumber')), ['1', '2', '3'])
})

test('complete verifies size and sha256 through the bucket, then records once', async () => {
  const key = backupV2Key('node-a', NOW, SHA)
  const { bucket, objects } = fakeBucket()
  const devices = new Map<string, BackupV2Device>()
  const complete = (body: Record<string, unknown>) => backupV2NodeAction('complete', 'node-a', { key, sha256: SHA, size: 100, ...body }, env(bucket), NOW, devices)
  await rejectsCode(complete({}), 'backup_v2_object_missing')
  objects.set(key, { key, size: 99, uploaded: new Date(NOW), checksums: { sha256: Buffer.from(SHA, 'hex').buffer } })
  await rejectsCode(complete({}), 'backup_v2_size_mismatch')
  objects.set(key, { key, size: 100, uploaded: new Date(NOW), checksums: { sha256: Buffer.from('b'.repeat(64), 'hex').buffer } })
  await rejectsCode(complete({}), 'backup_v2_sha256_mismatch')
  await rejectsCode(complete({ sha256: 'b'.repeat(64) }), 'backup_v2_sha256_key_mismatch')
  await rejectsCode(backupV2NodeAction('complete', 'node-b', { key, sha256: SHA, size: 100 }, env(bucket), NOW, devices), 'backup_v2_invalid_key')
  objects.set(key, { key, size: 100, uploaded: new Date(NOW), customMetadata: { sha256: SHA } })
  const r = await complete({ summary: { plainSize: 4096, tables: [{ name: 'connectors', rows: 3, bytes: 8192, included: true }, { name: 'job_runs', rows: -1, bytes: 1, included: false, reason: 'excluded' }], restoreTest: 'local_ok' } })
  assert.deepEqual(r.body, { backup: { key, sha256: SHA, size: 100, verifiedAt: NOW, verified: true } })
  assert.equal(r.record?.history.length, 1)
  assert.equal(r.record?.summary?.tables.length, 2)
  devices.set('node-a', r.record!)

  // Restore: latest of this device, or another device's backup by name.
  const get = await backupV2NodeAction('presign-get', 'node-a', {}, env(bucket), NOW, devices)
  assert.equal((get.body as { key: string }).key, key)
  assert.equal(new URL((get.body as { url: string }).url).searchParams.get('X-Amz-SignedHeaders'), 'host')
  const other = await backupV2NodeAction('presign-get', 'node-new', { device: 'node-a' }, env(bucket), NOW, devices)
  assert.equal((other.body as { sha256: string }).sha256, SHA)
  await rejectsCode(backupV2NodeAction('presign-get', 'node-new', {}, env(bucket), NOW, devices), 'backup_v2_no_verified_backup')
  await rejectsCode(backupV2NodeAction('presign-get', 'node-a', { key: 'backups/node-a/x.wbk' }, env(bucket), NOW, devices), 'backup_v2_unknown_key')
  const latest = await backupV2NodeAction('latest', 'node-new', {}, {}, NOW, devices)
  assert.equal((latest.body as { devices: unknown[] }).devices.length, 1)
})

test('retention keeps 24h, one per day for 30 days, then one per month', async () => {
  const H = 3600_000, D = 24 * H
  const at = (ms: number, n: string) => ({ key: n, uploaded: NOW - ms })
  const objs = [at(1 * H, 'h1'), at(2 * H, 'h2'), at(23 * H, 'h23'),
    at(D + H, 'd1-new'), at(D + 2 * H, 'd1-old'),
    at(40 * D, 'm-a'), at(41 * D, 'm-b'), at(400 * D, 'old-a')]
  const del = backupV2RetentionDeletes(objs, NOW)
  assert.ok(!del.includes('h1') && !del.includes('h2') && !del.includes('h23') && !del.includes('d1-new'))
  assert.ok(del.includes('d1-old'))
  assert.ok(del.includes('m-b') && !del.includes('m-a') && !del.includes('old-a'))

  const objects = new Map<string, BackupV2Object>()
  for (const [i, age] of [H, D + H, D + 2 * H].entries()) {
    const key = backupV2Key('node-a', NOW - age, String(i).repeat(64))
    objects.set(key, { key, size: 1, uploaded: new Date(NOW - age) })
  }
  const { bucket, deleted } = fakeBucket(objects)
  assert.equal((await pruneBackupsV2({ BACKUP_BUCKET: bucket }, NOW, { dryRun: true })).deleted.length, 1)
  assert.equal(deleted.length, 0)
  await pruneBackupsV2({ BACKUP_BUCKET: bucket }, NOW)
  assert.equal(deleted.length, 1)
  assert.equal((await pruneBackupsV2({}, NOW)).reason, 'backup_v2_not_configured')
})

test('changes: pending upload, commit compare-and-swap, non-fast-forward, peer list, gc', async () => {
  const { bucket, objects, deleted } = fakeBucket()
  const devices = new Map<string, ChangesDevice>()
  const A = 'a'.repeat(64), B = 'b'.repeat(64)
  const hlc = (n: number) => `${n.toString(16).padStart(13, '0')}.000000.node-a`
  await rejectsCode(changesNodeAction('presign-put', 'node-a', { sha256: A, size: 10 }, {}, NOW, devices), 'backup_v2_not_configured')
  const put = await changesNodeAction('presign-put', 'node-a', { sha256: A, size: 10 }, env(bucket), NOW, devices)
  const body = put.body as { key: string; url: string; headers: Record<string, string> }
  assert.equal(body.key, changesPendingKey('node-a', A))
  assert.equal(body.headers['if-none-match'], '*')
  assert.equal(new URL(body.url).searchParams.get('X-Amz-SignedHeaders'), 'content-length;host;if-none-match;x-amz-checksum-sha256;x-amz-meta-sha256')
  assert.equal(put.changes, undefined, 'presign writes nothing')

  const commit = (sha: string, parent: string, size = 10) => changesNodeAction('commit', 'node-a',
    { sha256: sha, parent, size, hlcFrom: hlc(1), hlcTo: hlc(2), usage: { day: '2027-01-02', up: 10, down: 0 } }, env(bucket), NOW, devices)
  await rejectsCode(commit(A, ''), 'changes_object_missing')
  objects.set(changesPendingKey('node-a', A), { key: changesPendingKey('node-a', A), size: 10, uploaded: new Date(NOW), customMetadata: { sha256: 'c'.repeat(64) } })
  await rejectsCode(commit(A, ''), 'changes_sha256_mismatch')
  objects.set(changesPendingKey('node-a', A), { key: changesPendingKey('node-a', A), size: 10, uploaded: new Date(NOW), checksums: { sha256: new Uint8Array(Buffer.from(A, 'hex')).buffer } })
  await rejectsCode(commit(A, '', 11), 'changes_size_mismatch')
  await rejectsCode(changesNodeAction('commit', 'node-a', { sha256: A, parent: '', size: 10, hlcFrom: hlc(2), hlcTo: hlc(1) }, env(bucket), NOW, devices), 'changes_invalid_hlc')
  const first = await commit(A, '')
  assert.deepEqual(first.body, { head: A, committed: true })
  assert.equal(first.wakePeers, true)
  devices.set('node-a', first.changes!)
  assert.deepEqual((await commit(A, '')).body, { head: A, committed: true }, 'retried commit is idempotent')
  // Stale parent: non-fast-forward with Gate's head, nothing written.
  const nff = await commit(B, '')
  assert.deepEqual(nff.body, { error: 'changes_non_fast_forward', head: A, committed: false })
  assert.equal(nff.changes, undefined)
  objects.set(changesPendingKey('node-a', B), { key: changesPendingKey('node-a', B), size: 10, uploaded: new Date(NOW), customMetadata: { sha256: B } })
  const second = await commit(B, A)
  devices.set('node-a', second.changes!)
  assert.deepEqual(second.changes!.commits.map(c => [c.sha256, c.parent]), [[A, ''], [B, A]])

  // Peers see referenced commits after their cursor, in chain order; never their own.
  const list = await changesNodeAction('list', 'node-b', { cursors: {}, usage: { day: '2027-01-02', up: 0, down: 20 } }, env(bucket), NOW, devices)
  const items = (list.body as { items: { device: string; sha256: string; parent: string; url: string }[] }).items
  assert.deepEqual(items.map(i => [i.sha256, i.parent]), [[A, ''], [B, A]])
  assert.equal(new URL(items[0]!.url).pathname, '/wick-agent/' + changesPendingKey('node-a', A))
  assert.equal(list.changes?.usage[0]?.down, 20, 'pull usage is recorded for the dashboard')
  const after = await changesNodeAction('list', 'node-b', { cursors: { 'node-a': A } }, env(bucket), NOW, devices)
  assert.deepEqual((after.body as { items: { sha256: string }[] }).items.map(i => i.sha256), [B])
  assert.equal(((await changesNodeAction('list', 'node-a', {}, env(bucket), NOW, devices)).body as { items: unknown[] }).items.length, 0)
  const unknown = await changesNodeAction('list', 'node-b', { cursors: { 'node-a': 'd'.repeat(64) } }, env(bucket), NOW, devices)
  assert.deepEqual((unknown.body as { resync: string[] }).resync, ['node-a'])

  // gc: unreferenced pending objects older than a day; referenced ones stay.
  const stray = changesPendingKey('node-a', 'e'.repeat(64)), fresh = changesPendingKey('node-a', 'f'.repeat(64))
  objects.set(stray, { key: stray, size: 1, uploaded: new Date(NOW - 2 * 86400_000) })
  objects.set(fresh, { key: fresh, size: 1, uploaded: new Date(NOW - 3600_000) })
  const old = objects.get(changesPendingKey('node-a', A))!
  objects.set(changesPendingKey('node-a', A), { ...old, uploaded: new Date(NOW - 5 * 86400_000) })
  assert.deepEqual((await pruneChangesPending({ BACKUP_BUCKET: bucket }, [...devices.values()], NOW)).deleted, [stray])
  assert.deepEqual(deleted, [stray])
  const view = changesOwnerStatus([...devices.values()])
  assert.equal(view[0]?.head, B)
  assert.equal(view[0]?.commits, 2)
})

test('owner backup v2 requests: cooldown, force only for run, tolerant node report', async () => {
  const { newBackupV2Request, parseBackupV2Report, BACKUP_V2_REQUEST_COOLDOWN } = await import('../src/backup-v2.ts')
  const run = newBackupV2Request('backup_v2_run', 'req-1', NOW, null)
  assert.equal(run.force, true)
  assert.equal(run.deliveredAt, null)
  assert.equal(newBackupV2Request('backup_v2_status', 'req-2', NOW, null).force, false)
  assert.throws(() => newBackupV2Request('backup_v2_run', 'req-3', NOW + 1000, run), (e: unknown) => e instanceof BackupV2Error && e.code === 'backup_v2_request_cooldown')
  assert.equal(newBackupV2Request('backup_v2_run', 'req-4', NOW + BACKUP_V2_REQUEST_COOLDOWN, run).id, 'req-4')
  const rep = parseBackupV2Report({ requestId: 'req-1', intent: 'backup_v2_run', state: 'failed', reason: 'backup_v2_presign_failed', detail: 'x'.repeat(5000), size: -1, extra: 1 }, NOW)
  assert.equal(rep.state, 'failed')
  assert.equal(rep.detail?.length, 2000)
  assert.equal(rep.size, null)
  assert.equal(rep.verified, false)
  assert.throws(() => parseBackupV2Report({ verified: true }, NOW), (e: unknown) => e instanceof BackupV2Error && e.code === 'backup_v2_report_state_missing')
})

test('owner request is delivered once and only within 10 minutes', async () => {
  const { newBackupV2Request, deliverableBackupV2Request, BACKUP_V2_REQUEST_TTL } = await import('../src/backup-v2.ts')
  const req = newBackupV2Request('backup_v2_status', 'req-ttl', NOW, null)
  assert.equal(BACKUP_V2_REQUEST_TTL, 600_000)
  assert.equal(deliverableBackupV2Request(req, NOW + BACKUP_V2_REQUEST_TTL)?.id, 'req-ttl')
  assert.equal(deliverableBackupV2Request(req, NOW + BACKUP_V2_REQUEST_TTL + 1), null)
  assert.equal(deliverableBackupV2Request({ ...req, deliveredAt: NOW + 1 }, NOW + 2), null)
  assert.equal(deliverableBackupV2Request({ ...req, completedAt: NOW + 1 }, NOW + 2), null)
  assert.equal(deliverableBackupV2Request(null, NOW), null)
})
