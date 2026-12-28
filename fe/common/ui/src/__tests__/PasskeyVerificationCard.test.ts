import { render, screen } from "@testing-library/svelte";
import { describe, expect, test } from "vitest";
import PasskeyVerificationCard from "../PasskeyVerificationCard.svelte";

describe("shared passkey verification card", () => {
  test.each([
    { title: "Unlock Admin", body: "Confirm once to unlock all Admin pages.", explicit: false, approval: false, backURL: "/admin" },
    { title: "Unlock Web Terminal", body: "Confirm to use the web terminal.", explicit: true, approval: false, backURL: "/" },
    { title: "Verify it's you", body: "Wick asks again every 24 hours.", explicit: false, approval: true, backURL: "" },
  ])("renders common controls for $title", (props) => {
    const { container } = render(PasskeyVerificationCard, { props: { ...props, email: "user@example.com" } });
    expect(screen.getByRole("heading", { name: props.title })).toBeDefined();
    expect(screen.getByText(new RegExp(props.body.replaceAll(".", "\\.")))).toBeDefined();
    expect(screen.getByRole("button", { name: "Verify with passkey" }).hasAttribute("data-explicit")).toBe(props.explicit);
    expect((screen.getByRole("button", { name: "Cancel" }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: "Recheck access" }) as HTMLButtonElement).disabled).toBe(false);
    expect(screen.getByRole("button", { name: "Sign out" }).closest("form")?.getAttribute("action")).toBe("/auth/logout");
    expect(container.querySelector("#passkey-progress")).not.toBeNull();
    expect(Boolean(screen.queryByRole("button", { name: "Approve from a signed-in device" }))).toBe(props.approval);
    expect(Boolean(screen.queryByRole("link", { name: "Back to dashboard" }))).toBe(Boolean(props.backURL));
  });
});
