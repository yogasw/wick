(() => {
 const mode = document.getElementById("passkey-register") ? "register" : document.getElementById("passkey-verify") ? "verify" : "login";
 const button = document.getElementById("passkey-" + mode);
 const status = document.getElementById("passkey-status");
 if (!button) return;
 button.addEventListener("click", async () => {
  button.disabled = true;
  status.textContent = "";
  try {
   if (!window.PublicKeyCredential || !window.isSecureContext) throw new Error("Passkeys require a supported browser and secure origin.");
   const registration = mode === "register";
   const base = registration ? "/profile/passkeys/" : mode === "verify" ? "/auth/passkey/verify/" : "/auth/passkey/";
   // finish carries the page query: ?next= for verify, ?name= for register.
   let query = mode === "verify" ? window.location.search : "";
   const nameInput = document.getElementById("passkey-name");
   if (registration && nameInput && nameInput.value.trim()) query = "?name=" + encodeURIComponent(nameInput.value.trim());
   const request = async (suffix, body) => {
    const response = await fetch(base + suffix + (suffix === "finish" ? query : ""), {method:"POST", credentials:"same-origin", headers:{"Content-Type":"application/json"}, body:JSON.stringify(body)});
    if (!response.ok) throw new Error(await response.text());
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
   const result = await request("finish", data);
   window.location.assign(result.redirect);
  } catch (error) {
   status.textContent = error.message || "Passkey operation failed.";
  } finally {
   button.disabled = false;
  }
 });
})();
