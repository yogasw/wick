---
name: wick-ui-skins
description: Use when someone asks to make, change, install, remove, pick or debug a wick SKIN — "buatkan skin tema taman", "make me a space theme for wick", "ganti tampilan wick jadi ...", "skin-ku tidak muncul", "hapus skin X". A css skin is a folder (manifest.json + tokens.css/custom.css + image/font assets) layered over a built-in theme; an app skin also ships its own screen in app/ that becomes wick's home. Installed per user (or globally by an admin) with no wick rebuild. Covers the folder rules, the palette variables, what the stylesheet checker refuses, installing through the ui_skins connector or /api/skins, and reading validation errors. Not for HTML artifacts in chat (wick-html-widget) and not for changing wick's own built-in themes.
---

# wick skins

A skin restyles wick for one person (personal) or everyone (global, admin
only). A css skin is data, not code: CSS and images, no script. An app
skin (`"type":"app"`) also ships its own screen in `app/` (index.html +
js/css/images); while active, that screen is wick's home and the 🎨 button
switches back. Full reference:
`docs/guide/ui-skins.md`. Working example: `plugins/skin/space/` in the wick
repo. Read those instead of guessing; this file is the checklist.

## Before you start

- Skins are on by default. If the list call says `enabled: false`, an admin
  switched them off (`ui_skins_enabled`); tell the person.
- Personal skins belong to the person you act for. Never try to install into
  or remove someone else's skin; the API ignores any owner you pass anyway.
- Global skins need an admin. If the caller is not one, install it as a
  personal skin instead and say so.

## App skin (own screen)

- `manifest.json` with `"type":"app"` (no `"app"` field), plus
  `app/index.html` and whatever it loads (html, js, css, json, svg, images,
  fonts; ≤ 200 files). Relative links only: wick serves `/` with a `<base>`
  pointing at the skin folder and adds the 🎨 button itself.
- The screen runs with the viewer's wick session. Personal = only its owner
  sees it, at once; global (shared) = admin installs it.
- Shape to copy: `manifest.json` + `app/index.html` + `app/app.js` (a Svelte
  or plain bundle built into `app/`).

### Build it with Svelte + bun (default)

An app skin is a small app, so write it as one unless the owner asks for
plain files:

- Source in `fe/` next to `app/`: Svelte 5 components (`src/App.svelte`,
  `src/components/*.svelte`, `src/lib/*.ts`), one concern per file, so
  pieces are imported and reused instead of one long HTML page.
- Tooling is bun, never npm: `bun install`, `bun run build` (Vite with
  `@sveltejs/vite-plugin-svelte`, library mode, IIFE, `outDir: "../app"`,
  `emptyOutDir: false` so `index.html` stays). On a shared host run the
  build through the host's build queue.
- Reuse wick's own front-end packages through a Vite alias to the wick
  source (e.g. the living avatar) and link `/public/css/app.css` in
  `app/index.html` so wick components render at their real size.
- `app/index.html` stays tiny: the stylesheet, a mount element with data
  attributes (API paths), and `<script src="app.js">`.
- Install only `manifest.json` + `app/` (the built output); `fe/` is the
  source and is kept in the owner's repo, not shipped.

Plain HTML/CSS/JS is still fine when the owner asks for it or the screen
is a single static page: same folder rules, just no build step.

## Make a skin

1. Copy the `space` example's shape:
   ```
   <key>/manifest.json   {"key","label","type":"css","contract":"ui-v1","base"}
   <key>/tokens.css      palette
   <key>/custom.css      extras (optional)
   <key>/assets/         png/jpg/webp/gif/avif/woff/woff2 only
   ```
2. `key`: lowercase letters, digits, dashes, ≤ 40 chars. `base`: a built-in
   theme id (`github-dark`, `github-light`, `dracula`, `nord`, …). It decides
   light vs dark.
3. Scope EVERY rule to `.wick-skin-<key>`. Override wick's palette
   variables as `R G B` triplets (no commas):
   - dark base: `--color-navy-600..900` (surfaces), `--color-black-600/700` (text)
   - light base: `--color-white-100..400` (surfaces/borders), `--color-black-800/900` (text)
4. Images: put them in `assets/` and reference `url(assets/<file>)`. No SVG.
5. Keep text readable (contrast) and give the person a short description of
   the look before installing.

## Keep it fast

Skin selectors match hundreds of elements, so a costly effect is paid
hundreds of times and the whole UI lags (hover, typing):
- no `backdrop-filter` on broad selectors (`[class*="bg-navy-8"]` …); use a
  translucent background instead,
- no `:has()`; it is re-checked on every keystroke,
- no `background-attachment: fixed`; put the image on a fixed
  `body::before` layer (`position: fixed; inset: 0; z-index: -1`).

With that layer, put the base colour on the skin class (it sits on
`<html>`) and keep `body { background: transparent; }`, or the body colour
covers the image. Style `:focus-visible` on buttons and links only; text
boxes keep wick's own focus look.

These still install, but validate/install/list return them in `warnings`.
Fix every warning before you hand a skin over.

## Never write

`@import`, any `url()` outside `assets/` (`https:`, `//`, `/`, `data:`, `..`),
`expression()`, `behavior:`, `-moz-binding`, `javascript:`, `image-set()`,
backslash escapes, `</`, `.js`/`.svg`/`.html` files. The checker refuses
them; do not try to work around it.

## Install, pick, remove

Use the `ui_skins` connector plugin when it is installed (one fixed
instance, no setup; `wick_get` it for the exact ops). Otherwise the REST API, as the signed-in user:

| Step | Call |
|---|---|
| Check | `POST /api/skins/validate` `{"files": {...}}` |
| Install / update | `POST /api/skins` `{"scope":"user","files": {...}}` |
| List | `GET /api/skins` |
| Remove | `DELETE /api/skins/user/<key>` |

`files` maps relative path → content; binary assets as `"base64:<data>"`.
Always validate first and fix every message in `errors` (a refused install
answers `422` with the same list). Installing an existing key replaces it.

To use it, the person picks the skin's label in the account menu's **Skin**
row (it is a normal theme choice: saved on the account, remembered on the
device, shown on the sign-in page when global).

## Debug "my skin does not show"

1. `GET /api/skins` → `enabled`? Is the skin there, `valid: true`?
2. `valid: false` → read `errors`, fix, re-install.
3. Valid but the page looks like the base theme → the person picked a
   different theme, or the page needs a refresh after re-install.
4. Image missing → path not under `assets/`, wrong case, or an SVG.
