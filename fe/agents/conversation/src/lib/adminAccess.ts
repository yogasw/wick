import type { AdminAccess } from "./api/team.js";

/** The three host-access levels of a Team agent, in the order shown. */
export const ADMIN_ACCESS_OPTIONS: { value: AdminAccess; label: string; hint: string }[] = [
  { value: "off", label: "Off", hint: "Default rules: the agent works inside its own folder and never touches the host." },
  { value: "admin", label: "Admin", hint: "Clean up outside its folder, edit env and service config, restart services, use sudo." },
  { value: "full_host", label: "Full host", hint: "Everything in Admin, plus SSH config and keys, firewall, users and groups." },
];

export const ADMIN_ACCESS_NOTE =
  "Applies only when a wick admin sends the message; anyone else, a schedule or another agent gets the default rules. " +
  "The agent lists the exact commands and asks for one approval before anything destructive. Only a wick admin can change this.";

/** A stored or missing value as a known level; anything unknown is off. */
export function adminAccessOf(v: string | null | undefined): AdminAccess {
  return v === "admin" || v === "full_host" ? v : "off";
}
