// Provider brand from a "type" or "type/name" value — the fixed set that has
// a mark under /public/img/providers. Shared by the composer picker, the
// providers list and the provider detail header so every surface agrees.
export type ProviderBrand = "claude" | "codex" | "gemini" | "opencode" | "omp" | "agy" | "wick" | "other";

export function providerBrand(value: string): ProviderBrand {
  const t = (value.split("/")[0] || "").toLowerCase();
  if (t === "opencode") return "opencode";
  if (t === "omp") return "omp";
  // Antigravity CLI is its own provider, not gemini: its own mark.
  if (t === "agy" || t.includes("antigravity")) return "agy";
  if (t.includes("claude")) return "claude";
  if (t.includes("codex") || t.includes("openai")) return "codex";
  if (t.includes("gemini")) return "gemini";
  if (t.includes("wick")) return "wick";
  return "other";
}
