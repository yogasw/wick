import { defineConfig } from "vite";
import { svelte } from "@sveltejs/vite-plugin-svelte";
import path from "node:path";

// Standalone shared card for the server-rendered signed-in verification route.
export default defineConfig({
  plugins: [svelte()],
  build: {
    outDir: path.resolve(__dirname, "../../../web/public/lib"),
    emptyOutDir: false,
    lib: {
      entry: path.resolve(__dirname, "src/passkey-entry.ts"),
      name: "WickPasskeyCard",
      formats: ["iife"],
      fileName: () => "wick-passkey.js",
    },
    sourcemap: false,
  },
});
