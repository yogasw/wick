import { describe, test, expect, vi } from "vitest";
import { get } from "svelte/store";
import type { GitStatusSnapshot } from "$lib/api/scm";

const getRepos = vi.fn();
const setActiveRepo = vi.fn((..._a: unknown[]) => Promise.resolve());
vi.mock("$lib/api/scm", () => ({
  getRepos: (...a: unknown[]) => getRepos(...a),
  setActiveRepo: (...a: unknown[]) => setActiveRepo(...a),
}));

import { sessionID, snapshot, activeRepo, loaded, loadRepos, applySnapshot } from "$lib/stores/scm";

function snap(rel: string): GitStatusSnapshot {
  return {
    repos: [{ rel } as GitStatusSnapshot["repos"][number]],
    statuses: {},
    active: rel,
    active_explicit: true,
    total_changed: 0,
  };
}

// The SCM bundle's stores outlive the island: switching to a session in
// another project remounts the panel against the SAME module state.
describe("scm store across a session switch", () => {
  test("a fetch for the previous session landing after the switch is dropped", async () => {
    sessionID.set("old");
    let resolveOld!: (s: GitStatusSnapshot) => void;
    getRepos.mockImplementationOnce(() => new Promise((r) => { resolveOld = r; }));
    const pending = loadRepos();

    sessionID.set("new");
    resolveOld(snap("old-project-repo"));
    await pending;

    expect(get(snapshot).repos).toEqual([]);
    expect(get(activeRepo)).not.toBe("old-project-repo");
    expect(localStorage.getItem("wick.scm.activeRepo.new")).not.toBe("old-project-repo");
  });

  test("switching session clears the previous session's repo list", async () => {
    sessionID.set("a");
    getRepos.mockResolvedValueOnce(snap("repo-a"));
    await loadRepos();
    expect(get(snapshot).repos.map((r) => r.rel)).toEqual(["repo-a"]);

    sessionID.set("b");
    expect(get(snapshot).repos).toEqual([]);
  });
});

function two(active: string): GitStatusSnapshot {
  return {
    repos: [{ rel: "repo-a" }, { rel: "repo-b" }] as GitStatusSnapshot["repos"],
    statuses: {},
    active,
    active_explicit: true,
    total_changed: 0,
  };
}

describe("scm store while a repo pick is being saved", () => {
  test("snapshots still naming the old repo do not flip the selection back", async () => {
    sessionID.set("pick");
    applySnapshot(two("repo-a"));
    expect(get(activeRepo)).toBe("repo-a");

    let resolveSave!: () => void;
    setActiveRepo.mockImplementationOnce(() => new Promise<void>((r) => { resolveSave = r; }));
    activeRepo.set("repo-b");

    // The server has not stored the pick yet: its pushes still say repo-a.
    applySnapshot(two("repo-a"));
    applySnapshot(two("repo-a"));
    expect(get(activeRepo)).toBe("repo-b");

    resolveSave();
    await Promise.resolve();
    await Promise.resolve();
    applySnapshot(two("repo-b"));
    expect(get(activeRepo)).toBe("repo-b");

    // Once confirmed, a later move by the agent is followed again.
    applySnapshot(two("repo-a"));
    expect(get(activeRepo)).toBe("repo-a");
  });

  test("loaded is false until the first snapshot of a session arrives", () => {
    sessionID.set("fresh");
    expect(get(loaded)).toBe(false);
    applySnapshot(two("repo-a"));
    expect(get(loaded)).toBe(true);
  });
});
