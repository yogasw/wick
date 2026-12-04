# Skins

A **skin** restyles wick for one person (or, installed by an admin, for
everyone) without touching wick itself: a folder with a manifest, a
stylesheet and a few images, layered on top of one of the built-in themes.
Installing, updating or removing a skin never needs a wick rebuild or a
restart.

There are two kinds:

- a **css skin** is data, not code: it changes colours, fonts, backgrounds
  and effects, and cannot run script or load anything from outside its own
  folder;
- an **app skin** brings its own screen (HTML, script, styles) in `app/`.
  While it is active that screen *is* wick's home — not a tool page, not a
  redirect.

Personal and global skins can do the same things. The difference is who
sees them: a personal skin shows only for its owner, right after install;
sharing a skin with everyone (global) always goes through an admin.

## Turning skins off

Skins are on by default (`ui_skins_enabled = true`). An admin can switch
them off in **Admin → Configs**. While it is off:

- the theme pickers show only the built-in themes,
- a user who had picked a skin sees that skin's base theme,
- skin stylesheets and assets are not served.

Turning it off is also the emergency switch if a skin misbehaves.

## Who can do what

| | Personal skin | Global skin |
|---|---|---|
| Install / update / remove | the user, for themselves | admins |
| Visible in the picker to | its owner only | everyone, guests included |
| Stored in | `plugins/skins/users/<user id>/<key>/` | `plugins/skins/global/<key>/` |

The owner of a personal skin is always the signed-in caller; it is never a
request field, so nobody can install into or remove from someone else's
skins. A user may keep up to 20 personal skins.

## Picking a skin

The floating **🎨 button** is the one place to switch. It shows on every
page while any skin is installed — in Classic and in every skin, app
screens included — names the active look, and lists **Classic** plus every
skin you can use. Picking one switches fully: a css skin restyles the page
in place, an app skin opens its screen, and leaving an app skin returns to
the classic home. While an app skin is active the button also offers
**Open Classic in new window** (on the skin's screen) or **Back to
<skin>** (on a classic page). Drag the button anywhere; the spot is saved
on your profile.

The account menu also has a **Skin** row under **Theme** whenever skins are on.
It lists **Classic** (wick's own look, no skin) and every skin you can use,
global and your own, the moment it is installed. Picking one is the same
`POST /theme` as any theme, so the choice:

- is saved on the account and follows you to every device,
- is remembered on the device, so the **sign-in page** shows the last theme
  used there. Global skins render fully on the sign-in page; a personal skin
  shows its base theme until you are signed in.

## Folder layout

```
<key>/
  manifest.json   required
  tokens.css      the palette (optional if custom.css is present)
  custom.css      extra CSS: backgrounds, effects (optional)
  assets/         png, jpg, webp, gif, avif, woff, woff2
  README.md       optional
  VERSION         optional
```

Nothing else is accepted in a css skin (no `.js`, no `.svg`, no `.html`); an app skin adds its screen under `app/`.

### manifest.json

```json
{
  "key": "space",
  "label": "Space",
  "type": "css",
  "contract": "ui-v1",
  "base": "github-dark",
  "description": "Deep-blue night sky with a soft starfield.",
  "version": "0.1.0",
  "author": "you"
}
```

| Field | Rule |
|---|---|
| `key` | 1–40 chars, lowercase letters, digits, dashes. Must equal the folder name. |
| `label` | Shown in the picker, max 60 chars. |
| `type` | `css` (restyles wick) or `app` (replaces wick's home with its own screen in `app/`, see [App skins](#app-skins)). |
| `contract` | `ui-v1` (optional). |
| `base` | A built-in theme id the skin builds on: `light`, `dark`, `github-light`, `github-dark`, `material-light`, `material-dark`, `solarized-light`, `solarized-dark`, `dracula`, `nord`, `gruvbox-dark`, `monokai`. Decides light vs dark. |

### App skins

An app skin replaces wick's home with a screen of its own, such as an
office view of your agents. The screen ships inside the skin:

```
office/
  manifest.json   { "key": "office", "label": "Office", "type": "app", "base": "github-dark" }
  app/
    index.html    required
    app.js        any html, js, css, json, svg, images, fonts (up to 200 files)
```

While it is active, `/` serves `app/index.html` with a `<base>` pointing
at the skin's folder (so relative links work), the active theme's classes
on `<html>`, and wick's 🎨 button added before `</body>`. The rest of the
files are served from `/skins/me/<key>/app/` (personal) or
`/skins/global/<key>/app/` (global). The screen runs with the viewer's
wick session, so it reads the same APIs the viewer could — install only
screens you trust. `/?classic=1` always opens the classic home.
`tokens.css` / `custom.css` are optional for an app skin.

Write the screen as a small Svelte 5 app built with bun (`fe/` source,
Vite library build into `app/app.js`), so it is split into components and
can import wick's own front-end pieces; plain HTML/CSS/JS works too when
the screen is simple. Only `manifest.json` and `app/` are installed.

### tokens.css

When the skin is active, `<html>` carries its base theme's classes plus
`wick-skin wick-skin-<key>`. Scope every rule to `.wick-skin-<key>` and
override wick's palette variables. Values are `R G B` triplets without
commas, the same format the built-in themes use:

```css
.wick-skin-space {
  --color-navy-600: 52 64 120;   /* dark: borders, raised */
  --color-navy-700: 28 34 78;
  --color-navy-800: 15 19 48;    /* dark: main background */
  --color-navy-900: 8 10 30;     /* dark: deepest */
  --color-black-600: 228 232 255; /* dark: primary text */
  --color-black-700: 156 170 230; /* dark: secondary text */
}
```

Light skins override the light set instead: `--color-white-100` … `-400`
(surfaces and borders) and `--color-black-800` / `-900` (text).

### custom.css

Any other CSS, still scoped to `.wick-skin-<key>`:

```css
.wick-skin-space body {
  background-image: url(assets/stars.webp);
  background-attachment: fixed;
}
```

### What the checker refuses

Every stylesheet is checked when a skin is installed and again when it is
loaded. It refuses, with a message naming the file:

- `@import`
- `url(...)` that is not a relative path under `assets/`
  (no `https://`, `//`, `/`, `data:` or `..`)
- `expression()`, `behavior:`, `-moz-binding`, `javascript:`, `image-set()`
- backslash escapes and `</`
- stylesheets over 256 KB, assets over 2 MB, more than 50 assets, more than
  10 MB in total

A skin that fails the check is listed with its errors and is never offered
or served.

### Warnings

Some effects are allowed but make the whole UI slow, because skin selectors
usually match hundreds of elements: `backdrop-filter`, `:has()` and
`background-attachment: fixed`. The skin still installs; validate, install
and list return a `warnings` list naming each one. Use a translucent
background instead of a blur, target elements directly, and put a background
image on a fixed `body::before` layer.

## API

All endpoints need a signed-in user. Write calls take `application/json`.

| Method | Path | What |
|---|---|---|
| `GET` | `/api/skins` | `{enabled, skins[]}`: global skins + your own, with `valid`, `errors`, `mine`, `can_edit`, `selected` |
| `GET` | `/api/skins/{global\|user}/{key}` | one skin + its served CSS |
| `POST` | `/api/skins/validate` | check a skin without installing it |
| `POST` | `/api/skins` | install or update (`scope`: `user` default, `global` for admins) |
| `DELETE` | `/api/skins/{global\|user}/{key}` | remove |

Install body: files as path → content. Text files as-is, binary assets
prefixed with `base64:`.

```json
{
  "scope": "user",
  "files": {
    "manifest.json": "{\"key\":\"space\",\"label\":\"Space\",\"base\":\"github-dark\"}",
    "tokens.css": ".wick-skin-space { --color-navy-800: 15 19 48; }",
    "assets/stars.webp": "base64:UklGR..."
  }
}
```

A refused skin answers `422` with `{"valid": false, "errors": [...]}`.
Installing a skin with an existing key replaces it in place (written to a
staging folder and swapped, so a half-written skin is never served).

Served files:

- `/skins/global/<key>/skin.css`, `/skins/global/<key>/assets/<file>`
- `/skins/me/<key>/skin.css`, `/skins/me/<key>/assets/<file>`: your own
  personal skin, `404` for anyone else

## For agents: the `ui_skins` connector

The `ui_skins` connector plugin (`plugins/connector/ui_skins`) wraps the API
above so an agent can manage skins for the person it acts for:
`skin_list`, `skin_get`, `skin_validate`, `skin_install`, `skin_remove`.
`files` is the same path → content object, passed as a JSON string.

It is a fixed connector: installing the plugin creates its single instance,
so there is nothing to set up. It calls `/api/skins` through the plugin Host
API's Rest door **as the acting user**, so the same rules apply as in the
browser. Reads use `rest.read` (on by default); install and remove use
`rest.write`, which an admin allows once for this plugin under
**Admin → Plugins**.

The built-in skill `wick-ui-skins` tells agents how to build a skin and what
the checker refuses.

## Troubleshooting

| Symptom | Check |
|---|---|
| Skin not in the picker | `ui_skins_enabled` still on? `GET /api/skins` → is it `valid`? Read `errors`. |
| Picked a skin, page looks like the base theme | The skin was removed, broke, or skins were turned off. |
| Background image missing | The file must be under `assets/` and referenced as `url(assets/<file>)`; SVG is not allowed. |
| `415` on install | Send `Content-Type: application/json`. |

## Example

`plugins/skin/space/` in the wick repository is a complete, small example.
See [Authoring a skin](/plugins/authoring-skin) for a step-by-step walkthrough.

## What's next

Skins with their own pages and logic (`"type": "app"`, written in Svelte or
plain JS and run on a separate origin) are planned; the `type` field is
already reserved for them.
