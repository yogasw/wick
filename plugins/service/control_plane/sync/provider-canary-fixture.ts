// Transfer double, not a provider emulator. It verifies every 185 MiB byte
// stream and retains only 1 MiB synthetic block per object. No live R2.
import type {DigestAccumulator} from "./stream-multipart.ts";
const MiB = 1024 * 1024;
function stream(block: Uint8Array, size: number) {
  let sent = 0;
  return new ReadableStream({pull(c) {
    if (sent === size) return c.close();
    const part = block.subarray(0, Math.min(size - sent, block.length));
    sent += part.length;
    c.enqueue(part);
  }});
}
export function fixture(newDigest: () => DigestAccumulator, failRetry = false) {
  const objects = new Map<string, any>();
  const counters = {parts:0, completed:0, create:0, tries:0, reads:0, deletes:0};
  const markerWrites: any[] = [];
  const staging = {
    async head(key: string) { return objects.get(key) ?? null; },
    async put(key: string, body: string, options: any) {
      if (options.onlyIf && objects.has(key)) return null;
      const value = JSON.parse(body);
      markerWrites.push(value);
      const obj = {key, value};
      objects.set(key, obj);
      return obj;
    },
    async createMultipartUpload(key: string, opts: any) {
      counters.create++;
      const digest = newDigest(), writer = digest.getWriter();
      let size = 0, block: Uint8Array;
      return {uploadId: "fixture", async uploadPart(partNumber: number, data: Uint8Array) {
        if (data.length > 8 * MiB) throw Error("part too large");
        if (size === 0) block = data.slice(0, MiB);
        size += data.length;
        counters.parts++;
        await writer.write(data);
        return {partNumber, etag: String(partNumber)};
      }, async complete(parts: any[]) {
        if (parts.length !== 24 || size !== 185 * MiB) throw Error("multipart size");
        counters.completed++;
        await writer.close();
        const checksum = await digest.digest;
        const obj = {key,size,checksums: {sha256: checksum},customMetadata:opts.customMetadata,block};
        objects.set(key,obj);
        return obj;
      }, async abort() {await writer.abort();}};
    },
    async get(key: string) {
      const obj = objects.get(key);
      return obj ? {...obj, body:stream(obj.block,obj.size)} : null;
    },
    async delete(key: string) { counters.deletes++; objects.delete(key); },
  };
  const immutable = {
    async head(key: string) { return objects.get(key) ?? null; },
    async get(key: string) { counters.reads++; return staging.get(key); },
    async put(key: string, body: ReadableStream, opts: any) {
      counters.tries++;
      if (opts.onlyIf.get("If-None-Match") !== "*") throw Error("unconditional write");
      if (objects.has(key)) {
        if (failRetry) throw Error("synthetic second call provider unavailable");
        return null;
      }
      const staged = [...objects.values()].find(o => o.key.startsWith("wick-snapshot-stream-stage/"));
      const h = newDigest();
      let size = 0;
      await body.pipeThrough(new TransformStream({transform(chunk,c){size += chunk.length; c.enqueue(chunk);}})).pipeTo(h);
      const sum = await h.digest;
      if (size !== staged.size || new Uint8Array(sum).some((v,i)=>v!==new Uint8Array(staged.checksums.sha256)[i])) {
        throw Error("promotion bytes differ");
      }
      const obj = {...staged, key, checksums:{sha256:sum}, customMetadata:opts.customMetadata};
      objects.set(key,obj);
      return obj;
    },
    async delete(key: string) { counters.deletes++; objects.delete(key); },
  };
  return {env:{STAGING:staging, IMMUTABLE:immutable} as unknown as {STAGING:R2Bucket,IMMUTABLE:R2Bucket},
    counters, objects, markerWrites};
}
