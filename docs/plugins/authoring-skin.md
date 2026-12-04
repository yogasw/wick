# Authoring a skin

A skin is the lightest kind of wick plugin: no binary, no build step, just a
folder. This walkthrough makes a skin from scratch and installs it for
yourself. For the full rules see [Skins](/guide/ui-skins).

## 1. Start from the example

Copy `plugins/skin/space/` from the wick repository and rename the folder to
your key, e.g. `garden/`.

```
garden/
  manifest.json
  tokens.css
  custom.css
```

## 2. Write the manifest

```json
{
  "key": "garden",
  "label": "Garden",
  "type": "css",
  "contract": "ui-v1",
  "base": "github-light"
}
```

`base` decides whether the skin is light or dark. Pick the built-in theme
closest to what you want; anything you do not override stays as it is.

## 3. Set the palette

Scope everything to `.wick-skin-<key>`. Light bases use the `white` and
dark-text variables, dark bases the `navy` and light-text ones:

```css
.wick-skin-garden {
  --color-white-100: 243 248 239;  /* main surface */
  --color-white-200: 233 242 226;  /* subtle surface */
  --color-white-300: 207 227 200;  /* borders */
  --color-white-400: 170 200 160;  /* strong borders */
  --color-black-800: 95 115 86;    /* muted text */
  --color-black-900: 31 45 26;     /* text */
}
```

Values are `R G B` triplets without commas.

## 4. Add extras (optional)

`custom.css` takes any CSS, still scoped to the skin class. Images go in
`assets/` and are referenced relatively:

```css
.wick-skin-garden body {
  background-image: url(assets/leaves.webp);
  background-size: cover;
  background-attachment: fixed;
}
```

Allowed assets: png, jpg, webp, gif, avif, woff, woff2 (≤ 2 MB each).

## 5. Check it

```bash
curl -s -X POST "$WICK/api/skins/validate" \
  -H 'Content-Type: application/json' -b "$COOKIE" \
  -d @payload.json
```

`payload.json` holds `{"files": {...}}` as described in
[Skins → API](/guide/ui-skins#api). Fix every message in `errors`.

## 6. Install and pick it

Send the same payload to `POST /api/skins` (`"scope": "user"`), open the
account menu, and pick **Garden** from the theme list. Re-installing with the
same key updates the skin in place; refresh the page to see it.

To remove it: `DELETE /api/skins/user/garden`.

## Tips

- Keep it fast: skin selectors match hundreds of elements. Avoid
  `backdrop-filter` and `:has()` on broad selectors, and put a background
  image on a fixed `body::before` layer instead of `background-attachment:
  fixed`. Otherwise hover and typing lag.

- Keep text readable: check contrast between your text and surface colours.
- Test the pages you use most (Team, a chat, settings) before sharing a
  global skin.
- If something looks off, pick a built-in theme again; nothing a skin does
  is permanent.
