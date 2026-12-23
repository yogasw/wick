(() => {
 // ceremony runs one WebAuthn round trip against the server and returns the
 // finish response. mode: "register", "verify" or "login"; query is appended
 // to the finish call (?next= for verify, ?name= for register). Shared with
 // devices.js, which confirms an approval with a fresh verify.
 const ceremony = async (mode, query) => {
  if (!window.PublicKeyCredential || !window.isSecureContext) throw new Error("Passkeys require a supported browser and secure origin.");
  const registration = mode === "register";
  const base = registration ? "/profile/passkeys/" : mode === "verify" ? "/auth/passkey/verify/" : "/auth/passkey/";
  const request = async (suffix, body) => {
   const url = base + suffix + (suffix === "finish" || mode === "verify" ? (query || "") : "");
   const send = () => fetch(url, {method:"POST", credentials:"same-origin", headers:{"Content-Type":"application/json"}, body:JSON.stringify(body)});
   let response = await send();
   // A gateway error on "begin" (proxy hiccup, server swapping builds) is
   // retried: begin only issues a challenge. "finish" is not repeated, its
   // challenge may already be spent; the person presses the button again.
   for (let i = 0; i < 2 && suffix === "begin" && [502, 503, 504].includes(response.status); i++) {
    await new Promise(r => setTimeout(r, 1000 * (i + 1)));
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
  const {publicKey: raw} = await request("begin", {});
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
  const credential = registration ? await navigator.credentials.create({publicKey}) : await navigator.credentials.get({publicKey});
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
  return request("finish", data);
 };
 window.WickPasskey = {ceremony};

 const mode = document.getElementById("passkey-register") ? "register" : document.getElementById("passkey-verify") ? "verify" : "login";
 const button = document.getElementById("passkey-" + mode);
 const status = document.getElementById("passkey-status");
 if (!button) return;
 const run = async (automatic) => {
  if (button.disabled) return;
  button.disabled = true;
  status.textContent = "";
  try {
   let query = mode === "verify" ? window.location.search : "";
   const nameInput = document.getElementById("passkey-name");
   if (mode === "register" && nameInput && nameInput.value.trim()) query = "?name=" + encodeURIComponent(nameInput.value.trim());
   const result = await ceremony(mode, query);
   window.location.assign(result.redirect);
  } catch (error) {
   // A cancelled automatic prompt is not an error worth shouting about:
   // just offer the button to try again.
   if (automatic && error && error.name === "NotAllowedError") {
    status.textContent = "Passkey prompt closed. Press the button to try again.";
   } else {
    status.textContent = error.message || "Passkey operation failed.";
   }
   if (mode === "verify") button.textContent = "Try again";
  } finally {
   button.disabled = false;
  }
 };
 button.addEventListener("click", () => run(false));
 // The verify screen exists only to ask for a passkey, so open the prompt
 // right away; the button stays for a retry. A hidden tab cannot show the
 // prompt, so wait until it is visible.
 if (mode === "verify" && !button.hasAttribute("data-explicit")) {
  const start = () => { if (document.visibilityState === "visible") { document.removeEventListener("visibilitychange", start); run(true); } };
  document.addEventListener("visibilitychange", start);
  start();
 }
})();
