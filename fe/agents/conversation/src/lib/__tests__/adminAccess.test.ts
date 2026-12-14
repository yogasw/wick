import { describe, expect, it } from "vitest";
import { ADMIN_ACCESS_OPTIONS, adminAccessOf } from "../adminAccess.js";

describe("adminAccessOf", () => {
  it("keeps known levels and turns anything else off", () => {
    expect(adminAccessOf("admin")).toBe("admin");
    expect(adminAccessOf("full_host")).toBe("full_host");
    expect(adminAccessOf("off")).toBe("off");
    expect(adminAccessOf(undefined)).toBe("off");
    expect(adminAccessOf("root")).toBe("off");
  });
  it("offers off first", () => {
    expect(ADMIN_ACCESS_OPTIONS.map((o) => o.value)).toEqual(["off", "admin", "full_host"]);
  });
});
