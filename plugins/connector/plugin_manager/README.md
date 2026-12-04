# plugin_manager

Connector plugin for agents to list, install and remove tool plugins for the
person they act for. It calls wick's `/manager/api/user-plugins` through the
Host API Rest door as the acting user, so the same permission rules apply as
in the browser:

- a new tool plugin is personal to whoever installed it (an admin can share
  it later);
- a non-admin can install only while **Plugin auto install** is on (app
  settings, off by default), and only catalog tool plugins by name, never a
  URL, a file or another plugin kind;
- nobody can replace or remove a tool somebody else owns (an admin can
  remove any).

An admin must allow the plugin's `rest.write` scope once (Admin → Plugins)
for install and remove to work; listing needs only `rest.read`.

The shell route stays: `support-tools plugin install <name>` with
`WICK_CLI_TOKEN` also makes the tool personal to the token's user.
