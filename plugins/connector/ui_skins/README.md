# ui_skins

Connector plugin for agents to manage wick skins for the person they act for
(list, get, validate, install, remove). It calls wick's `/api/skins` through
the Host API Rest door as the acting user, so the same permission rules apply
as in the browser.

An admin must allow the plugin's `rest.write` scope once (Admin → Plugins)
for install/remove to work; reads need only `rest.read`.

See `docs/guide/ui-skins.md`.
