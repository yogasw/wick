import { describe, test, expect, vi, afterEach } from "vitest";
import { render, screen, fireEvent } from "@testing-library/svelte";
import TeamAccountMenu from "../TeamAccountMenu.svelte";

afterEach(() => vi.unstubAllGlobals());

const theme = { mode: "light" as const, light: "github-light", dark: "github-dark" };

function mount(over: Record<string, unknown> = {}) {
  const onSettings = vi.fn();
  render(TeamAccountMenu, {
    props: { viewerName: "Yoga Setiawan", viewerEmail: "yoga@example.com", theme, onSettings, ...over },
  });
  return { onSettings, button: screen.getByRole("button", { name: "Account menu" }) };
}

describe("TeamAccountMenu", () => {
  test("shared Agent settings retain the existing link and no duplicate Team settings", async () => {
    const { button } = mount({ settingsLabel: "Agent settings", settingsHref: "/tools/agents/settings", isAdmin: true });
    await fireEvent.click(button);
    expect(screen.getByRole("menuitem", { name: "Agent settings" }).getAttribute("href")).toBe("/tools/agents/settings");
    expect(screen.queryByRole("menuitem", { name: "Team settings" })).toBeNull();
  });

  test("theme dropdown keeps quick mode buttons and posts the chosen palette", async () => {
    const { button } = mount({ themes: [{ ID: "github-light", Label: "GitHub Light", IsDark: false }, { ID: "dracula", Label: "Dracula", IsDark: true }] });
    await fireEvent.click(button);
    await fireEvent.click(screen.getByRole("button", { name: "Pick theme" }));
    expect(screen.getByRole("menuitemradio", { name: "Light" })).toBeTruthy();
    const form = screen.getByRole("button", { name: "Dracula" }).closest("form")!;
    expect(form.getAttribute("action")).toBe("/theme");
    expect((form.querySelector('input[name="theme"]') as HTMLInputElement).value).toBe("dracula");
  });

  test("live handover and new serving PID use one update indicator", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => ({ ok: true, json: async () => ({ pid: 2, app_version: "1.2.4", wick_version: "0.9.0", commit: "abcdef1234", update_available: false }) })));
    const { button } = mount({ isAdmin: true, appVersion: "1.2.3", servingPID: "1", updateAvailable: true });
    await fireEvent.click(button);
    await vi.waitFor(() => expect(screen.getByText("New build is running")).toBeTruthy());
    expect(screen.getByText("abcdef1")).toBeTruthy();
    expect(screen.queryByTestId("update-status")).toBeNull();
    expect(screen.getByRole("button", { name: "Reload page" })).toBeTruthy();
  });
  test("device alerts: red dot on the row and a Devices item with the count", async () => {
    const { button } = mount({ deviceAlerts: 2 });
    expect(screen.getByTestId("device-alert-dot")).toBeTruthy();
    await fireEvent.click(button);
    const item = screen.getByTestId("device-alert-item");
    expect(item.getAttribute("href")).toBe("/profile/devices");
    expect(item.textContent).toContain("2");
  });

  test("device alerts refresh from the server and clear when none are left", async () => {
    vi.stubGlobal("fetch", vi.fn(async (url: string) => ({ ok: true, json: async () => (String(url).includes("/profile/devices/alerts") ? { count: 0 } : {}) })));
    mount({ deviceAlerts: 1 });
    await vi.waitFor(() => expect(screen.queryByTestId("device-alert-dot")).toBeNull());
  });

  test("top-bar variant (templ pages): avatar only, opens downward, offers Agents", async () => {
    const { button } = mount({ compact: true, placement: "down", showAgents: true });
    expect(screen.queryByTestId("account-name")).toBeNull();
    await fireEvent.click(button);
    const menu = screen.getByRole("menu");
    expect(menu.className).toContain("top-full");
    expect(menu.className).not.toContain("bottom-full");
    expect(screen.getByRole("menuitem", { name: "Agents" }).getAttribute("href")).toBe("/tools/agents");
  });

  test("sidebar variant has no Agents item (the Team | Agents switch covers it)", async () => {
    const { button } = mount();
    await fireEvent.click(button);
    expect(screen.queryByRole("menuitem", { name: "Agents" })).toBeNull();
    expect(screen.getByRole("menu").className).toContain("bottom-full");
  });

  test("closed by default; the row shows initial and name and announces a menu", () => {
    const { button } = mount();
    expect(button.getAttribute("aria-haspopup")).toBe("menu");
    expect(button.getAttribute("aria-expanded")).toBe("false");
    expect(button.textContent).toContain("Y");
    expect(button.textContent).toContain("Yoga Setiawan");
    expect(screen.queryByRole("menu")).toBeNull();
  });

  test("the row shows the viewer's picture like the Agents sidebar, initial without one", () => {
    mount({ viewerAvatar: "https://example.com/y.png" });
    expect(screen.getByTestId("account-avatar").getAttribute("src")).toBe("https://example.com/y.png");
  });

  test("no ↩ beside the name: the Team | Agents switch is the way back", () => {
    mount();
    expect(screen.queryByRole("link", { name: "Back to Agents" })).toBeNull();
  });

  test("the menu rises above the row (it sits at the sidebar's foot)", async () => {
    const { button } = mount();
    await fireEvent.click(button);
    expect(screen.getByRole("menu").className).toContain("bottom-full");
  });

  test("opens with the name, then items in order", async () => {
    const { button } = mount();
    await fireEvent.click(button);
    expect(button.getAttribute("aria-expanded")).toBe("true");
    const menu = screen.getByRole("menu");
    expect(menu.textContent).toContain("Yoga Setiawan");
    const labels = screen.getAllByRole("menuitem").map((el) => el.textContent?.trim());
    expect(menu.textContent).toContain("yoga@example.com");
    // Same items as wick's account menu; no Agents item (the switch covers it).
    // Team settings comes first, in its own section set apart by a divider.
    expect(labels).toEqual(["Team settings", "Profile", "Access Tokens", "Connected Apps", "MCP", "Mini Tools", "Sign out"]);
    const section = screen.getByTestId("space-settings");
    expect(section.className).toContain("border-b");
    expect(section.textContent?.trim()).toBe("Team settings");
    expect(screen.getByRole("menuitem", { name: "Mini Tools" }).getAttribute("href")).toBe("/mini-tools");
    expect(screen.getByRole("menuitem", { name: "Access Tokens" }).getAttribute("href")).toBe("/profile/tokens");
    expect(screen.getByRole("menuitem", { name: "Sign out" }).closest("form")!.getAttribute("action")).toBe("/auth/logout");
    const text = menu.textContent ?? "";
    expect(text.indexOf("Mini Tools")).toBeLessThan(text.indexOf("Theme"));
  });

  test("Theme posts the user's paired theme to /theme, current mode checked", async () => {
    mount();
    await fireEvent.click(screen.getByRole("button", { name: "Account menu" }));
    const light = screen.getByRole("menuitemradio", { name: "Light" });
    const dark = screen.getByRole("menuitemradio", { name: "Dark" });
    expect(light.getAttribute("aria-checked")).toBe("true");
    expect(dark.getAttribute("aria-checked")).toBe("false");
    const form = dark.closest("form")!;
    expect(form.getAttribute("action")).toBe("/theme");
    expect(form.getAttribute("method")).toBe("POST");
    expect((form.querySelector('input[name="theme"]') as HTMLInputElement).value).toBe("github-dark");
    expect((form.querySelector('input[name="redirect"]') as HTMLInputElement).value).toBe(location.pathname + location.search);
  });

  test("no Theme row without theme data", async () => {
    mount({ theme: null });
    await fireEvent.click(screen.getByRole("button", { name: "Account menu" }));
    expect(screen.queryByRole("menuitemradio")).toBeNull();
  });

  test("Team settings calls back and closes", async () => {
    const { onSettings, button } = mount();
    await fireEvent.click(button);
    await fireEvent.click(screen.getByRole("menuitem", { name: "Team settings" }));
    expect(onSettings).toHaveBeenCalledOnce();
    expect(screen.queryByRole("menu")).toBeNull();
  });

  test("Esc closes and gives focus back to the button; a press outside closes", async () => {
    const { button } = mount();
    await fireEvent.click(button);
    await fireEvent.keyDown(window, { key: "Escape" });
    expect(screen.queryByRole("menu")).toBeNull();
    await vi.waitFor(() => expect(document.activeElement).toBe(button));

    await fireEvent.click(button);
    await fireEvent.pointerDown(document.body);
    expect(screen.queryByRole("menu")).toBeNull();
  });

  test("Admin panel only for admins", async () => {
    mount({ isAdmin: true });
    await fireEvent.click(screen.getByRole("button", { name: "Account menu" }));
    expect(screen.getByRole("menuitem", { name: "Admin panel" }).getAttribute("href")).toBe("/admin");
  });

  test("non-admins get no Admin panel", async () => {
    mount();
    await fireEvent.click(screen.getByRole("button", { name: "Account menu" }));
    expect(screen.queryByRole("menuitem", { name: "Admin panel" })).toBeNull();
  });

  test("Viewing as: a dot on the row, and the banner posts Back to my account", async () => {
    mount({ viewingAs: "Member" });
    expect(screen.getByTestId("viewing-as-dot")).toBeTruthy();
    await fireEvent.click(screen.getByRole("button", { name: "Account menu" }));
    expect(screen.getByTestId("viewing-as").textContent).toContain("Viewing as Member");
    const form = screen.getByRole("button", { name: "Back to my account" }).closest("form")!;
    expect(form.getAttribute("action")).toBe("/admin/impersonate/stop");
    expect(form.getAttribute("method")).toBe("POST");
  });

  test("no banner and no dot when not viewing as someone", async () => {
    mount();
    expect(screen.queryByTestId("viewing-as-dot")).toBeNull();
    await fireEvent.click(screen.getByRole("button", { name: "Account menu" }));
    expect(screen.queryByTestId("viewing-as")).toBeNull();
  });

  test("versions show when known", async () => {
    mount({ appVersion: "1.2.3", wickVersion: "0.9.0", buildCommit: "1234567890abcdef1234567890abcdef12345678" });
    await fireEvent.click(screen.getByRole("button", { name: "Account menu" }));
    expect(screen.getByTestId("versions").textContent).toContain("1.2.3");
    expect(screen.getByTestId("versions").textContent).toContain("0.9.0");
    expect(screen.getByText("1234567").getAttribute("title")).toBe("1234567890abcdef1234567890abcdef12345678");
  });

  test("unknown commit is explicit", async () => {
    const { button } = mount({ appVersion: "1.2.3", buildCommit: "unknown" });
    await fireEvent.click(button);
    expect(screen.getByTestId("versions").textContent).toContain("unknown");
  });

  test("missing commit is omitted", async () => {
    const { button } = mount({ appVersion: "1.2.3" });
    await fireEvent.click(button);
    expect(screen.queryByText("Commit")).toBeNull();
  });
});
