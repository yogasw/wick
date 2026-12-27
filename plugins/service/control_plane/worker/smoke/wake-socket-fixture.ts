// Minimal RFC6455 client for the synthetic local Workerd fixture only.
// No production socket or credential is used by this test helper.
import assert from 'node:assert/strict'
import { createHash, randomBytes } from 'node:crypto'
import { request } from 'node:http'
import type { Duplex } from 'node:stream'

export async function openFixtureSocket(url: string, ticket: string) {
  const key = randomBytes(16).toString('base64')
  return new Promise<{ status: number; socket?: FixtureSocket }>((resolve, reject) => {
    const req = request(url, {
      headers: {
        Connection: 'Upgrade',
        Upgrade: 'websocket',
        'Sec-WebSocket-Version': '13',
        'Sec-WebSocket-Key': key,
        Authorization: 'WickWake ' + ticket
      }
    })
    req.setTimeout(5_000, () => req.destroy(new Error('upgrade timeout')))
    req.on('error', reject)
    req.on('response', (res) => {
      res.resume()
      resolve({ status: res.statusCode ?? 0 })
    })
    req.on('upgrade', (res, socket, head) => {
      try {
        assert.equal(res.statusCode, 101)
        assert.equal(
          res.headers['sec-websocket-accept'],
          createHash('sha1')
            .update(key + '258EAFA5-E914-47DA-95CA-C5AB0DC85B11')
            .digest('base64')
        )
        req.setTimeout(0)
        resolve({ status: 101, socket: new FixtureSocket(socket, head) })
      } catch (e) {
        socket.destroy()
        reject(e)
      }
    })
    req.end()
  })
}

class FixtureSocket {
  private buffer = Buffer.alloc(0)
  private messages: number[] = []
  private waits: ((v: number) => void)[] = []
  closed = false
  private readonly socket: Duplex
  constructor(socket: Duplex, head: Buffer) {
    this.socket = socket
    socket.on('data', (b) => this.feed(Buffer.from(b)))
    socket.on('close', () => {
      this.closed = true
    })
    socket.on('error', () => {
      this.closed = true
    })
    if (head.length) this.feed(head)
  }
  private feed(data: Buffer) {
    this.buffer = Buffer.concat([this.buffer, data])
    while (this.buffer.length >= 2) {
      const type = this.buffer[0] & 15,
        size = this.buffer[1] & 127
      assert.ok((this.buffer[0] & 128) !== 0 && (this.buffer[1] & 128) === 0 && size <= 125)
      if (this.buffer.length < size + 2) return
      const body = this.buffer.subarray(2, size + 2)
      this.buffer = this.buffer.subarray(size + 2)
      if (type === 8) {
        this.closed = true
        this.socket.destroy()
        return
      }
      assert.equal(type, 1)
      const value = JSON.parse(body.toString())
      assert.deepEqual(Object.keys(value), ['revision'])
      assert.ok(Number.isSafeInteger(value.revision) && value.revision >= 0)
      const waiter = this.waits.shift()
      if (waiter) waiter(value.revision)
      else this.messages.push(value.revision)
    }
  }
  async receive(timeout = 5000): Promise<number> {
    const existing = this.messages.shift()
    if (existing !== undefined) return existing
    return new Promise((resolve, reject) => {
      let cb: (v: number) => void
      const timer = setTimeout(() => {
        this.waits = this.waits.filter((w) => w !== cb)
        reject(Error('wake frame timeout'))
      }, timeout)
      cb = (v) => {
        clearTimeout(timer)
        resolve(v)
      }
      this.waits.push(cb)
    })
  }
  ack(revision: number) {
    const body = Buffer.from(JSON.stringify({ ack: revision })),
      mask = randomBytes(4)
    const data = Buffer.from(body)
    for (let i = 0; i < data.length; i++) data[i] ^= mask[i % 4]
    this.socket.write(Buffer.concat([Buffer.from([0x81, 0x80 | data.length]), mask, data]))
  }
  destroy() {
    this.socket.destroy()
  }
}
