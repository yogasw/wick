# Releasing a plugin

How a connector goes from source to "Available to install" in the wick
marketplace. Most of this is automated by CI — the manual steps are just
authoring the connector. Bump `VERSION` when you want a new tag.

## TWO separate release pipelines, SAME gate (PR → `release`)

Both core and plugin releases are deliberate: they run on a **pull request into
the `release` branch**, not on every push. They're split by path so one PR
triggers only one pipeline.

| PR into `release` touches… | Workflow that runs | What it builds |
|---|---|---|
| only `plugins/**` | `release-plugins.yml` (`paths: plugins/**`) | only the changed plugin(s) → zips → release → catalog |
| only core (anything else) | `release.yml` (`paths-ignore: plugins/**`) | the wick binary |
| both | both run | both, independently |

Why no cross-firing:

- **Plugin pipeline**: PR → `release`, `paths: plugins/connector|tool|job/**`.
  A core-only PR doesn't match → plugins aren't built.
- **Core pipeline**: PR → `release`, `paths-ignore: plugins/**`. A
  plugin-only PR is fully ignored → the core binary isn't rebuilt.
- Plugin release tags are `<name>/v<ver>` (e.g. `httpbin/v0.1.0`) — they start
  with the plugin name, so they never match the core `v*` tag triggers either.

> ⚠️ **Branch protection caveat:** never mark a path-filtered workflow as a
> *required status check*. When the path doesn't match, GitHub never starts the
> check, and a required-but-never-run check leaves the PR stuck "pending". Put
> required checks on the always-run test gate instead.

## Replacing a build

Run **Release plugins** with **all** and leave **force_all** off. The selector
reads the published master catalogs and compares each folder tree and recorded
shared SDK/dependency fingerprint. Legacy entries use release notes until the
catalog is regenerated. Unknown revisions rebuild once. The shared fingerprint
starts with the first release that records it. Use **force_all** to backfill
older builds or rebuild after changing target platforms.

The tag keeps its original commit. The release assets and notes change in place,
so a version alone cannot identify a historical build. Use a new version to
retain a rollback target. The catalog keeps URL strings and adds tree, shared,
released_at and zip_sha256 by platform. Clients compare the host archive first,
then the tree when no digest is available. Older installations without a hash
can show a one-time update. Only configured build targets are replaced.

Skins use manifest.json versions, skin/<key>@<version> tags and a separate
plugins/skins.json index. Extract the any-any ZIP for the existing skin folder
installer. Skin archives do not enter the executable plugin marketplace.

## The flow (per plugin)

```
1. Author     cp -r connector/_template connector/<name>   (edit connector.go;
              Meta.Key MUST equal the folder name)
2. Version    echo 0.2.0 > connector/<name>/VERSION
3. PR         open a PR from master → release that touches
              plugins/connector/<name>/**
        │
        ▼  release-plugins.yml runs
4. detect       compares published trees → [{kind:connector, name:<name>}]
5. build        wick plugin build --kind connector <name> --all
                  → <name>-0.2.0-<os>-<arch>.zip per target
6. release      gh release "<name>/v0.2.0"  with all the zips
7. update-catalog
                regenerates plugins.json from ALL live releases
                (latest version per plugin, os/arch → download URL)
                + backfills name + description from each manifest
                + commits plugins.json   [skip ci]
        │
        ▼
8. marketplace  app fetches raw plugins.json → <name> shows under
                "Available to install" → user clicks Download
```

Steps 4–8 are **fully automated**. You only do 1–3 (author, choose VERSION, open the PR).

Build targets come from the `BUILD_TARGETS_PLUGINS` Actions variable (comma-separated
`<os>/<arch>`, or `all`). It's separate from `BUILD_TARGETS` (the wick binary set) so
plugins can ship a wider set; unset → falls back to `BUILD_TARGETS`, then the default.

Each release also carries a `plugins.json` for that one plugin, written by
`wick plugin index --dir bin --key <name>` (relative asset urls +
`zip_sha256`). That is what a wick **GitHub source** reads — the catalog below
is only for the in-app marketplace of this repo.

## Plugins in another repo (reusable workflow)

A separate (e.g. private) plugins repo does not copy this pipeline. It calls
the reusable workflow, which detects every `<kind>/<key>/VERSION` without a
release tag, builds the targets, writes `plugins.json`, and publishes
`<key>/v<version>`:

```yaml
jobs:
  release:
    uses: yogasw/wick/.github/workflows/plugin-release.yml@master
    with:
      working-directory: plugins
      targets: linux/amd64,linux/arm64
    secrets: inherit   # PLUGIN_SIGNING_KEY, GO_PRIVATE_TOKEN (optional)
```

Inputs, secrets and signing: `docs/plugins/release.md`.

## Rebuild ALL plugins / re-release (backfill a new arch)

After widening `BUILD_TARGETS_PLUGINS` (say, adding `linux/arm64`), existing releases
lack the new zips. Backfill without bumping any VERSION:

Actions → **Release plugins** → *Run workflow* → leave **name** empty (or `all`) and
tick **force_all**. Every plugin rebuilds at its current VERSION; same-name zips on the
existing `<name>/v<ver>` release are replaced and new-arch zips added (the tag stays
on its original commit), then `update-catalog` regenerates plugins.json. Without
`force_all`, `all` builds new or changed revisions.

## Manual release (no CI)

```bash
# from the wick repo root (go.work resolves the local pkg/plugin)
go build -o /tmp/wick .

cd plugins
/tmp/wick plugin build --kind connector <name> --all        # → plugins/bin/*.zip
gh release create "<name>/v$(cat connector/<name>/VERSION)" bin/<name>-*.zip
# then either edit plugins.json by hand, or re-run the update-catalog job.
```

## Constraints (enforced, not just advised)

- **`Meta.Key` MUST equal the folder name.** Key is the one identity — source
  folder, zip name, install dir (`~/.wick/plugins/connectors/<key>`), runtime
  registry key, and catalog match all use it. `wick plugin build` fails if they
  differ. `Meta.Name` is the free display string (spaces/caps OK).
- **`key` must be a slug: lowercase `a-z`, digits, `_` only.** No `-`, spaces,
  slashes, or dots — enforced by `ValidateKey` at BOTH build and install time
  (`-` would break the `<key>-<ver>-<os>-<arch>.zip` split; `/`/`.` would let the
  install dir escape the plugins dir). Multi-word → `google_workspace`, not
  `google-workspace`.
- **`VERSION` is the source of truth.** The release tag, zip names, and catalog
  entry all read it. Keep it for a replacement build or bump it for a new tag.
- **Signing is optional.** Add `--sign-key <ed25519>` (manifest) and/or
  `--cosign-key <key>` (binary, external cosign CLI) to the build step. The host
  rejects a tampered binary regardless (sha256 in the manifest is always checked).

## Building the wick CLI in CI

The build job compiles the `wick` CLI from source via `go.work` (so it uses the
in-tree `pkg/plugin`). Once a wick release contains `pkg/plugin`, this can switch
to `go install github.com/yogasw/wick@<version>` — the version arrives via the
core-released dispatch. Until then it builds from this checkout.
