import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { JSDOM } from "jsdom";
import { resolveConfig } from "vite";
import { fileURLToPath } from "node:url";

test("the low-resource Vite runner discovers the passkey library config without flags", async () => {
  const root = fileURLToPath(new URL("../", import.meta.url));
  const config = await resolveConfig({ root }, "build");
  assert.equal(config.build.lib?.name, "WickPasskeyCard");
  assert.match(config.build.lib?.entry, /passkey-entry\.ts$/);
});

const bundle = readFileSync(new URL("../../../../web/public/lib/wick-passkey.js", import.meta.url), "utf8");
const controller = readFileSync(new URL("../../../../web/public/js/passkey.js", import.meta.url), "utf8");
const flush = () => new Promise(resolve => setImmediate(resolve));

for (const [gate, title, explicit, approval] of [
  ["admin-advanced", "Unlock Admin", false, false],
  ["webtty", "Unlock Web Terminal", true, false],
  ["provider-terminal", "Unlock Provider Terminal", true, false],
  ["", "Verify it's you", false, true],
]) {
  test(`built Svelte card binds shared browser controller: ${title}`, async () => {
    const dom = new JSDOM('<div id="passkey-verification-root"></div>', {
      url: "https://wick.example/auth/passkey/verify?gate=" + gate,
      runScripts: "outside-only",
      pretendToBeVisual: true,
    });
    try {
      const w = dom.window;
      const root = w.document.getElementById("passkey-verification-root");
      Object.assign(root.dataset, {
        email: "user@example.com",
        title,
        body: "Confirm with your passkey.",
        requireClick: String(explicit),
        approval: String(approval),
      });
      Object.defineProperty(w, "isSecureContext", { value: true });
      w.PublicKeyCredential = { parseRequestOptionsFromJSON: x => x };
      w.fetch = async () => Response.json({ publicKey: { challenge: "AQ" } });
      Object.defineProperty(w.navigator, "credentials", {
        value: {
          get: ({ signal }) => new Promise((resolve, reject) => {
            signal.addEventListener("abort", () => reject(new w.DOMException("cancelled", "AbortError")), { once: true });
          }),
        },
      });
      w.eval(bundle);
      assert.equal(root.querySelector("h1").textContent, title);
      w.eval(controller);
      const verify = root.querySelector("#passkey-verify");
      const cancel = root.querySelector("#passkey-cancel");
      const recheck = root.querySelector("#passkey-recheck");
      if (explicit) verify.click();
      await flush();
      assert.match(verify.textContent, /Waiting/);
      assert.equal(cancel.disabled, false);
      cancel.click();
      await flush();
      assert.match(verify.textContent, /Retry/);
      assert.equal(recheck.disabled, false);
      assert.equal(Boolean(root.querySelector("#approval-start")), approval);
    } finally {
      dom.window.close();
    }
  });
}
