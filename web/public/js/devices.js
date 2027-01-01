(() => {
 // Two halves of "approve a new sign-in from another device":
 //  - the verify screen of the NEW browser asks for approval, shows the
 //    number and waits;
 //  - the Devices page of a signed-in browser picks that number and confirms
 //    it with a fresh passkey.
 // A proxy error page is HTML; show a sentence instead of the markup.
 const errText = async (res) => { const t = await res.text(); return /^\s*</.test(t) ? "The server is not reachable right now (HTTP " + res.status + "). Try again in a moment." : t; };
 const post = (url, body) => fetch(url, {method:"POST", credentials:"same-origin", headers:{"Content-Type":"application/x-www-form-urlencoded"}, body:new URLSearchParams(body)});

 // ── New browser (verify screen) ─────────────────────────────
 const start = document.getElementById("approval-start");
 if (start) {
  const box = document.getElementById("approval-box");
  const codeEl = document.getElementById("approval-code");
  const status = document.getElementById("approval-status");
  const next = new URLSearchParams(window.location.search).get("next") || "/";
  let timer = null;
  const stop = () => { if (timer) clearTimeout(timer); timer = null; };
  const poll = async (id) => {
   try {
    const res = await fetch("/auth/passkey/approval/status?id=" + encodeURIComponent(id) + "&next=" + encodeURIComponent(next), {credentials:"same-origin", cache:"no-store"});
    if (!res.ok) throw new Error(await errText(res));
    const data = await res.json();
    if (data.status === "approved") { status.textContent = "Approved. Signing you in…"; window.location.assign(data.redirect || "/"); return; }
    if (data.status === "denied") { status.textContent = "The request was refused on your other device."; codeEl.textContent = ""; start.disabled = false; start.textContent = "Ask again"; return; }
    if (data.status === "expired") { status.textContent = "The request expired. Ask again."; codeEl.textContent = ""; start.disabled = false; start.textContent = "Ask again"; return; }
    status.textContent = "Waiting for approval… (" + (data.expires_in || 0) + "s left)";
    timer = setTimeout(() => poll(id), 2000);
   } catch (e) {
    status.textContent = (e && e.message) || "Lost contact with the server; retrying…";
    timer = setTimeout(() => poll(id), 4000);
   }
  };
  start.addEventListener("click", async () => {
   stop();
   start.disabled = true;
   status.textContent = "";
   try {
    const res = await post("/auth/passkey/approval/request", {});
    if (!res.ok) throw new Error(await errText(res));
    const data = await res.json();
    box.classList.remove("hidden");
    codeEl.textContent = String(data.code);
    status.textContent = "Waiting for approval…";
    poll(data.id);
   } catch (e) {
    box.classList.remove("hidden");
    status.textContent = (e && e.message) || "Could not ask for approval.";
    start.disabled = false;
   }
  });
 }

 // ── Signed-in browser (Devices page) ────────────────────────
 const page = document.querySelector("[data-devices-page]");
 if (!page) return;
 for (const card of page.querySelectorAll("[data-approval]")) {
  const id = card.getAttribute("data-approval");
  const status = card.querySelector("[data-approval-status]");
  const buttons = card.querySelectorAll("[data-approve-code]");
  for (const button of buttons) {
   button.addEventListener("click", async () => {
    buttons.forEach(b => b.disabled = true);
    status.textContent = "Confirm with your passkey…";
    try {
     // Every approval is confirmed with a passkey on this browser.
     if (!window.WickPasskey) throw new Error("Passkeys are unavailable on this page.");
     await window.WickPasskey.ceremony("verify", "?next=%2Fprofile%2Fdevices");
     const res = await post("/profile/devices/approve", {id, code:button.getAttribute("data-approve-code")});
     if (!res.ok) throw new Error(await errText(res));
     status.textContent = "Approved. The other device is signing in now.";
     setTimeout(() => window.location.assign("/profile/devices"), 1200);
    } catch (e) {
     status.textContent = (e && e.message) || "Approval failed.";
     buttons.forEach(b => b.disabled = false);
     if (e && /does not match|expired|answered/.test(e.message || "")) setTimeout(() => window.location.assign("/profile/devices"), 2500);
    }
   });
  }
 }
 // A request that arrives while the page is open shows up on its own.
 const known = Array.from(page.querySelectorAll("[data-approval]")).map(e => e.getAttribute("data-approval")).sort().join(",");
 const check = async () => {
  if (document.visibilityState !== "visible" || page.querySelector("[data-approve-code]:disabled")) return;
  try {
   const res = await fetch("/profile/devices/pending", {credentials:"same-origin", cache:"no-store"});
   if (!res.ok) return;
   const data = await res.json();
   if ((data.pending || []).slice().sort().join(",") !== known) window.location.reload();
  } catch (_) {}
 };
 setInterval(check, 5000);
})();
