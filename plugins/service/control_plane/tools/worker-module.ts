// Workerd and Miniflare load plain JavaScript modules. Smoke tests embed the
// TypeScript sources through this helper: it strips the erasable type syntax
// (no transpiling, positions are kept) and points relative ".ts" imports at
// the ".mjs" module names the embedded manifests use.
import { readFileSync } from "node:fs";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { stripTypeScriptTypes } from "node:module";
import { dirname, join, posix } from "node:path";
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

// Resolves each smoke entry's transitive relative Worker modules. Keep test
// manifests faithful to the bundle when new dependencies are added.
export async function writeWorkerModules(cwd: string, entries: readonly string[]): Promise<string[]> {
  const modules = new Set<string>();
  const root = new URL("../", import.meta.url);
  const imports = /(?:from\s*|import\s*\(?\s*)["'](\.{1,2}\/[^"']+\.mjs)["']/gu;
  async function visit(name: string): Promise<void> {
    if (modules.has(name)) return;
    modules.add(name);
    const output = join(cwd, name + ".mjs");
    await mkdir(dirname(output), { recursive: true });
    await writeModule(new URL(name + ".ts", root), output);
    const source = await readFile(output, "utf8");
    for (const match of source.matchAll(imports)) {
      await visit(posix.join(posix.dirname(name), match[1]).replace(/\.mjs$/u, ""));
    }
  }
  for (const entry of entries) await visit(entry);
  return [...modules];
}
