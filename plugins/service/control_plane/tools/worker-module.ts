// Workerd and Miniflare load plain JavaScript modules. Smoke tests embed the
// TypeScript sources through this helper: it strips the erasable type syntax
// (no transpiling, positions are kept) and points relative ".ts" imports at
// the ".mjs" module names the embedded manifests use.
import { readFileSync } from "node:fs";
import { writeFile } from "node:fs/promises";
import { stripTypeScriptTypes } from "node:module";
import { fileURLToPath } from "node:url";

const relativeTs = /((?:from|import)\s*\(?\s*["']\.{1,2}\/[^"']+)\.ts(["'])/gu;

export function workerModuleSource(source: string): string {
  return stripTypeScriptTypes(source, { mode: "strip" }).replace(relativeTs, "$1.mjs$2");
}

export function workerModule(file: string | { href: string }): string {
  const path = typeof file === "string" ? file : fileURLToPath(file.href);
  return workerModuleSource(readFileSync(path, { encoding: "utf8" }));
}

// Module name used inside an embedded manifest for a TypeScript source file.
export function moduleName(file: string): string {
  return file.replace(/\.ts$/u, ".mjs");
}

// Writes a TypeScript source as a plain JavaScript module file for workerd.
export async function writeModule(file: string | { href: string }, dest: string): Promise<void> {
  const path=typeof file==="string"?file:fileURLToPath(file.href);
  if(path.endsWith("/kms/workspace-recovery-rewrap.ts")){
    // Existing private Security composition uses this single bundle for the
    // reviewed pinned HPKE library, not a runtime bare package import.
    const {build}=await import("esbuild");
    const b=await build({entryPoints:[path],bundle:true,platform:"browser",external:["cloudflare:workers","node:crypto","crypto"],format:"esm",write:false});
    await writeFile(dest,b.outputFiles[0].text);return;
  }
  await writeFile(dest, workerModule(file));
}
