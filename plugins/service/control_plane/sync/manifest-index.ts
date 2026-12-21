// Monotonic pointer publication for one scope in a private SQLite Durable
// Object. A service binding must provide a verified publication decision;
// never forward scope or a successful receipt straight from a browser/node.
import { StorageError } from "./ciphertext-store.ts";

const ID = /^[A-Za-z0-9._-]{1,128}$/;
const DIGEST = /^[a-f0-9]{64}$/;

export interface PublicationDecision {
  workspace: string, dataset: string, source_node: string,
  generation: number, key_version: number, expected_generation: number, digest: string,
}
export interface PublishResult { generation: number, digest: string, created: boolean }
export type VerifyPublication<A, R> = (authorization: A, receipt: R) => Promise<PublicationDecision | null>;
export interface ManifestIndex<A, R> { publish(authorization: A, receipt: R): Promise<PublishResult> }
export type ManifestStorage = Pick<DurableObjectStorage, "sql" | "transactionSync">;
type HeadRow = { generation: number, key_version: number, digest: string };

function validID(value: unknown): boolean {
  return typeof value === "string" && ID.test(value) && value !== "." && value !== "..";
}

function validateDecision(value: PublicationDecision): void {
  const { workspace, dataset, source_node, generation, key_version, expected_generation, digest } = value;
  if (![workspace, dataset, source_node].every(validID) ||
      !Number.isSafeInteger(generation) || generation < 1 ||
      !Number.isSafeInteger(key_version) || key_version < 1 || key_version > 0xffffffff ||
      !Number.isSafeInteger(expected_generation) || expected_generation < 0 ||
      generation - 1 !== expected_generation ||
      typeof digest !== "string" || !DIGEST.test(digest)) {
    throw new StorageError("invalid_manifest_decision");
  }
}

// verifyPublication must validate the current publisher grant AND trusted
// storage receipt for this exact digest; otherwise it returns null. It owns
// the authorization boundary, not request fields. No public HTTP binding to
// this adapter is provided.
export function createManifestIndex<A, R>(storage: ManifestStorage, verifyPublication: VerifyPublication<A, R>): ManifestIndex<A, R> {
  storage.sql.exec(
    `CREATE TABLE IF NOT EXISTS snapshot_heads (
      workspace TEXT NOT NULL, dataset TEXT NOT NULL, source_node TEXT NOT NULL,
      generation INTEGER NOT NULL, key_version INTEGER NOT NULL, digest TEXT NOT NULL,
      PRIMARY KEY (workspace, dataset, source_node)
    ) WITHOUT ROWID`,
  );
  return Object.freeze<ManifestIndex<A, R>>({
    async publish(authorization, receipt) {
      const decision = await verifyPublication(authorization, receipt);
      if (!decision) throw new StorageError("not_authorized");
      validateDecision(decision);
      const { workspace, dataset, source_node, generation, key_version, expected_generation, digest } = decision;
      return storage.transactionSync(() => {
        const [prior] = storage.sql.exec<HeadRow>(
          `SELECT generation, key_version, digest FROM snapshot_heads
           WHERE workspace = ? AND dataset = ? AND source_node = ?`,
          workspace, dataset, source_node,
        ).toArray();
        if (prior?.generation === generation && prior.digest === digest && prior.key_version === key_version) {
          return { generation, digest, created: false };
        }
        if ((prior?.generation ?? 0) !== expected_generation || (prior?.key_version ?? 0) > key_version) {
          throw new StorageError("stale_manifest_publication");
        }
        storage.sql.exec(
          `INSERT INTO snapshot_heads (workspace, dataset, source_node, generation, key_version, digest)
           VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(workspace, dataset, source_node)
           DO UPDATE SET generation = excluded.generation, key_version = excluded.key_version, digest = excluded.digest`,
          workspace, dataset, source_node, generation, key_version, digest,
        );
        return { generation, digest, created: true };
      });
    },
  });
}
