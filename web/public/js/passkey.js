(() => {
 // ceremony runs one WebAuthn round trip against the server and returns the
 // finish response. mode: "register", "verify" or "login"; query is appended
 // to the finish call (?next= for verify, ?name= for register). Shared with
 // devices.js, which confirms an approval with a fresh verify.
 const ceremony = async (mode, query, {signal, onProgress = () => {}} = {}) => {
  if (!window.PublicKeyCredential || !window.isSecureContext) throw new Error("Passkeys require a supported browser and secure origin.");
  const registration = mode === "register";
  const base = registration ? "/profile/passkeys/" : mode === "verify" ? "/auth/passkey/verify/" : "/auth/passkey/";
  const request = async (suffix, body) => {
   signal?.throwIfAborted();
   const url = base + suffix + (suffix === "finish" || mode === "verify" ? (query || "") : "");
   const send = () => fetch(url, {method:"POST", credentials:"same-origin", headers:{"Content-Type":"application/json"}, body:JSON.stringify(body), signal});
   let response = await send();
   // A gateway error on "begin" (proxy hiccup, server swapping builds) is
   // retried: begin only issues a challenge. "finish" is not repeated, its
   // challenge may already be spent; the person presses the button again.
   for (let i = 0; i < 2 && suffix === "begin" && [502, 503, 504].includes(response.status); i++) {
    await new Promise(r => setTimeout(r, 1000 * (i + 1)));
    signal?.throwIfAborted();
    response = await send();
   }
   if (response.status === 428) {
    if (response.headers.get("X-Wick-Reauth")) throw new Error("For safety, sign out and sign in again, then add your first passkey within 10 minutes.");
    // Adding a passkey when you already own one needs a fresh proof.
    window.location.assign("/auth/passkey/verify?next=" + encodeURIComponent(window.location.pathname));
    throw new Error("Confirm with an existing passkey first.");
   }
   if (!response.ok) {
    // Never print a proxy's HTML error page into the form.
    const text = await response.text();
    if ([502, 503, 504].includes(response.status) || /^\s*</.test(text)) throw new Error("The server is not reachable right now (HTTP " + response.status + "). Please try again in a moment.");
    throw new Error(text.trim() || "Passkey operation failed (HTTP " + response.status + ").");
   }
   return response.json();
  };
  onProgress("checking");
  const {publicKey: raw} = await request("begin", {});
  signal?.throwIfAborted();
  const decode = value => Uint8Array.from(atob(value.replace(/-/g,"+").replace(/_/g,"/").padEnd(Math.ceil(value.length / 4)*4,"=")), c => c.charCodeAt(0));
  const encode = value => btoa(String.fromCharCode(...new Uint8Array(value))).replace(/\+/g,"-").replace(/\//g,"_").replace(/=+$/,"");
  let publicKey;
  if (registration && PublicKeyCredential.parseCreationOptionsFromJSON) {
   publicKey = PublicKeyCredential.parseCreationOptionsFromJSON(raw);
  } else if (!registration && PublicKeyCredential.parseRequestOptionsFromJSON) {
   publicKey = PublicKeyCredential.parseRequestOptionsFromJSON(raw);
  } else {
   publicKey = {...raw, challenge:decode(raw.challenge)};
   if (raw.user) publicKey.user = {...raw.user, id:decode(raw.user.id)};
   for (const field of ["excludeCredentials","allowCredentials"]) {
    if (raw[field]) publicKey[field] = raw[field].map(c => ({...c,id:decode(c.id)}));
   }
  }
  onProgress("waiting");
  const credential = registration ? await navigator.credentials.create({publicKey, signal}) : await navigator.credentials.get({publicKey, signal});
  signal?.throwIfAborted();
  if (!credential) throw new Error("Passkey operation cancelled.");
  let data;
  if (credential.toJSON) data = credential.toJSON();
  else {
   const r = credential.response;
   const response = {clientDataJSON:encode(r.clientDataJSON)};
   if (registration) {
    response.attestationObject = encode(r.attestationObject);
    response.transports = r.getTransports?.() || [];
   } else {
    response.authenticatorData = encode(r.authenticatorData);
    response.signature = encode(r.signature);
    if (r.userHandle) response.userHandle = encode(r.userHandle);
   }
   data = {id:credential.id, rawId:encode(credential.rawId), type:credential.type, response, clientExtensionResults:credential.getClientExtensionResults()};
  }
  signal?.throwIfAborted();
  onProgress("confirming");
  return request("finish", data);
 };
 window.WickPasskey = {ceremony};

 const mode = document.getElementById("passkey-register") ? "register" : document.getElementById("passkey-verify") ? "verify" : "login";
 const button = document.getElementById("passkey-" + mode);
 const status = document.getElementById("passkey-status");
 if (!button) return;
 const cancel = document.getElementById("passkey-cancel");
 const recheck = document.getElementById("passkey-recheck");
 const progress = document.getElementById("passkey-progress");
 const defaultLabel = button.textContent;
 let active = null;
 let finishing = false;
 const busy = (value) => {
  button.disabled = value;
  if (recheck) recheck.disabled = value;
  if (cancel) cancel.disabled = !value || finishing;
  if (progress) {
   progress.classList.toggle("hidden", !value);
   progress.classList.toggle("flex", value);
  }
  button.setAttribute("aria-busy", String(value));
 };
 const showPhase = (phase) => {
  finishing = phase === "confirming";
  if (cancel) cancel.disabled = finishing;
  const phases = {
   checking: ["Checking passkey…", "Requesting a new challenge from Wick."],
   waiting: ["Waiting for passkey…", "Confirm the passkey prompt on your device."],
   confirming: ["Verifying…", "Confirming your proof with Wick."],
  };
  button.textContent = phases[phase][0];
  status.textContent = phases[phase][1];
 };
 const run = async () => {
  if (active || button.disabled) return;
  const current = new AbortController();
  active = current;
  finishing = false;
  busy(true);
  try {
   let query = mode === "verify" ? window.location.search : "";
   const nameInput = document.getElementById("passkey-name");
   if (mode === "register" && nameInput && nameInput.value.trim()) query = "?name=" + encodeURIComponent(nameInput.value.trim());
   const result = await ceremony(mode, query, {signal:current.signal,onProgress:showPhase});
   status.textContent = "Verified. Opening page…";
   window.location.assign(result.redirect);
  } catch (error) {
   if (current.signal.aborted || error?.name === "AbortError" || error?.name === "NotAllowedError") {
    status.textContent = "Passkey request closed or timed out. Select Retry to request a new challenge.";
   } else {
    status.textContent = error.message || "Passkey operation failed.";
   }
   button.textContent = mode === "verify" ? "Retry with passkey" : defaultLabel;
  } finally {
   active = null;
   finishing = false;
   busy(false);
  }
 };
 cancel?.addEventListener("click", () => {
  if (!active || finishing) return;
  cancel.disabled = true;
  status.textContent = "Cancelling passkey request…";
  active.abort();
 });
 recheck?.addEventListener("click", async () => {
  if (active || recheck.disabled) return;
  finishing = true;
  busy(true);
  status.textContent = "Checking existing Advanced access…";
  try {
   const query = new URLSearchParams(window.location.search);
   query.set("recheck", "1");
   const response = await fetch("/auth/passkey/verify?" + query, {credentials:"same-origin",cache:"no-store",redirect:"error",headers:{Accept:"application/json"}});
   if (response.status === 428) {
    status.textContent = "Advanced is still locked. Select Retry with passkey.";
    button.textContent = "Retry with passkey";
    return;
   }
   if (!response.ok) throw new Error("Could not recheck access. Try again.");
   const result = await response.json();
   status.textContent = "Already verified. Opening page…";
   window.location.assign(result.redirect);
  } catch (error) {
   status.textContent = error.message || "Could not recheck access. Try again.";
  } finally {
   finishing = false;
   busy(false);
  }
 });
 button.addEventListener("click", () => run());
 // The verify screen exists only to ask for a passkey, so open the prompt
 // right away; the button stays for a retry. A hidden tab cannot show the
 // prompt, so wait until it is visible.
 if (mode === "verify" && !button.hasAttribute("data-explicit")) {
  const start = () => { if (document.visibilityState === "visible") { document.removeEventListener("visibilitychange", start); run(); } };
  document.addEventListener("visibilitychange", start);
  start();
 }
})();
