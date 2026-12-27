"use strict";
const el = (id) => document.getElementById("ex-" + id);
const base = document.getElementById("exchange").dataset.base;
const guest = location.pathname.endsWith("/open");
const [initial, share] = location.hash.slice(1).split(".");
let id = initial;
let info,
  apiRequest,
  file,
  textMode = false,
  objectURL,
  timer,
  poll,
  busy = false;
const bytes = (n) =>
  n < 1000
    ? n + " B"
    : n < 1e6
      ? (n / 1000).toFixed(1) + " KB"
      : (n / 1e6).toFixed(2) + " MB";
const show = (key, visible = true) => {
  el(key).hidden = !visible;
};
const set = (key, value) => {
  el(key).textContent = value;
};
function status(message, error = false) {
  el("status").dataset.error = String(error);
  set("status", message);
}
function action(fn) {
  return async () => {
    if (busy) return;
    busy = true;
    try {
      await fn();
    } catch (err) {
      status(err.message, true);
    } finally {
      busy = false;
    }
  };
}
async function request(op, body, extra = {}) {
  const headers = { "X-Exchange-Action": op, "X-Exchange-ID": id, ...extra };
  if (guest) headers["X-Exchange-Share"] = share;
  if (info?.key && ["send", "take"].includes(op))
    headers["X-Exchange-Key"] = info.key;
  let res;
  try {
    res = await fetch(base + (guest ? "/public" : "/browser"), {
      method: "POST",
      headers: base.startsWith("/c/")
        ? Object.fromEntries(
            Object.entries(headers).map(([k, v]) => [
              k.replace(/^X-/, "X-Connector-"),
              v,
            ]),
          )
        : headers,
      body,
      // An ingress gateway may need its own cookie on the same origin.
      // Wick still authenticates this public route with the exchange grant.
      credentials: "same-origin",
      redirect: "manual",
      cache: "no-store",
    });
  } catch {
    throw new Error("Could not reach Secure Exchange. Reload the page and try again.");
  }
  if (res.type === "opaqueredirect" || res.redirected || (res.status >= 300 && res.status < 400))
    throw new Error("The API request was redirected. Sign in to the Wick domain and reopen this link.");
  if (!res.ok)
    throw new Error(
      {
        400: "Check required fields, template format, or transfer settings.",
        401: "Your session expired. Reload to sign in again.",
        403: "Incorrect password or access denied.",
        404: "This transfer is unavailable, expired, or already opened.",
        409: "The transfer changed. Reload the page.",
        410: "This transfer has already been opened.",
        413: info?.form ? "Structured responses cannot exceed 64 KiB." : "File size cannot exceed 50 MB.",
        429: "The server is busy. Try again shortly.",
      }[res.status] || "Transfer failed. Check your connection and try again.",
    );
  return res;
}
function countdown() {
  const seconds = Math.ceil((Date.parse(info.expires) - Date.now()) / 1000);
  if (seconds <= 0) {
    finish("This transfer has expired.");
    return;
  }
  const duration =
    seconds >= 86400
      ? Math.ceil(seconds / 86400) + " days"
      : seconds >= 3600
        ? Math.ceil(seconds / 3600) + " hours"
        : Math.floor(seconds / 60) +
          ":" +
          String(seconds % 60).padStart(2, "0");
  set("time", "Expires in " + duration);
  el("time").title = new Date(info.expires).toLocaleString("en");
}
function resetData() {
  if (objectURL) URL.revokeObjectURL(objectURL);
  objectURL = null;
  el("image").removeAttribute("src");
  el("save").removeAttribute("href");
  set("preview", "");
  for (const field of ["input", "text", "pass", "unlock", "url", "api-url", "api-key", "template"])
    el(field).value = "";
  show("api-access", false);
  apiRequest = null;
  set("api-help", "");
  clearStructured();
  resetPasskeyVisibility();
  file = null;
  info = null;
  clearInterval(timer);
  clearTimeout(poll);
}
function finish(message) {
  resetData();
  for (const key of ["write", "read", "link", "command", "cancel", "time"])
    show(key, false);
  set("title", message);
  set("intro", "The preview was cleared from this page.");
  status("");
}
function transferActions() {
  const canReceive = !guest && info.direction === "to_shell" && info.ready;
  const canSend = !guest && info.direction === "to_browser" && !info.ready;
  show("command", canReceive || canSend);
  show("copy-prompt", canReceive);
  show("create-api-key", canReceive || canSend);
  set("create-api-key", canSend ? "Generate API upload key" : "Generate API read key");
}
async function refresh() {
  info = await (await request("info")).json();
  clearInterval(timer);
  timer = setInterval(countdown, 1000);
  countdown();
  if (!info) return;
  show("time");
  show("cancel", !guest);
  const sharing = info.direction === "share";
  transferActions();
  status("");
  if (info.writer && info.ready) {
    show("write", false);
    set("title", "Transfer ready");
    set("intro", info.name + " · " + bytes(info.size));
    if (info.public) {
      el("url").value = new URL(info.public, location.origin).href;
      show("link");
      status(
        info.locked
          ? "Send the password separately."
          : "Share only with trusted recipients.",
      );
    } else {
      status("Generate a read key or copy the AI prompt.");
      el("command").open = true;
    }
    return;
  }
  if (info.writer) {
    set("title", sharing ? "Share by link" : "Send to terminal");
    set(
      "intro",
      sharing
        ? "Choose a file or text. The recipient link appears after upload."
        : "Send to your Wick terminal without pasting the contents into chat.",
    );
    show("write");
    show("protect", sharing);
    if (info.form) {
      renderStructured(info.form);
    } else {
      show("structured", false);
      show("tabs");
      tab(textMode);
    }
    set("send", sharing ? "Create link" : "Send to terminal");
    return;
  }
  if (!info.ready) {
    set("title", "Waiting for an upload");
    set("intro", "Generate an upload key to receive a transfer on this page.");
    el("command").open = true;
    poll = setTimeout(action(refresh), 3000);
    return;
  }
  show("command", false);
  show("read");
  show("read-form");
  set("title", "You have a transfer");
  set("intro", info.locked ? "Enter the password from the sender." : "Your transfer is ready to open.");
  show("unlock-group", info.locked);
  el("unlock").required = info.locked;
  resetPasskeyVisibility();
  show("read-rule", info.once);
  set("name", info.name || (info.locked ? "Password-protected transfer" : "Private transfer"));
  set("meta", bytes(info.size) + " · " + (guest ? "Link access" : "Wick account"));
  set("policy", info.once ? "One-time access" : "Repeat access");
  set("open", info.once ? "Open once" : "Open transfer");
}
function selectFile(files) {
  file = files.length === 1 ? files[0] : null;
  if (file && file.size > 50000000) file = null;
  set("file-name", file?.name || "Choose or drop a file");
  set(
    "size",
    file
      ? bytes(file.size) + " · Click to replace"
      : "One file, up to 50 MB",
  );
  status(file ? "" : "Choose one file, up to 50 MB.", !file);
  el("send").disabled = !file;
}
function tab(text) {
  textMode = text;
  show("drop", !text);
  show("secret", text);
  el("text-tab").setAttribute("aria-pressed", String(text));
  el("file-tab").setAttribute("aria-pressed", String(!text));
  el("send").disabled = text ? !el("text").value : !file;
  status("");
}
function clearStructured() {
  for (const input of el("fields").querySelectorAll("input, textarea"))
    input.value = "";
  el("fields").replaceChildren();
  el("template").value = "";
  el("template").dataset.masked = "false";
  el("template-toggle").setAttribute("aria-pressed", "false");
  set("template-toggle", "Hide text");
  show("structured", false);
}
function renderStructured(spec) {
  clearStructured();
  show("tabs", false);
  show("drop", false);
  show("secret", false);
  show("structured");
  const template = spec.mode === "template";
  set("structured-title", template ? "Fill the template" : "Fill the requested fields");
  set("format-note", "Output: response." + spec.format + " · Sent privately to your Wick terminal.");
  show("template-editor", template);
  if (template) {
    el("template").value = spec.fields.map((field) => field.name + "=").join("\n");
  } else {
    for (const [index, field] of spec.fields.entries()) {
      const group = document.createElement("div");
      group.className = "ex-form-field";
      const label = document.createElement("label");
      const input = document.createElement(field.type === "textarea" ? "textarea" : "input");
      input.id = "ex-field-" + index;
      label.htmlFor = input.id;
      label.textContent = (field.label || field.name) + (field.required ? " *" : "");
      if (field.label && field.label !== field.name) {
        const name = document.createElement("small");
        name.className = "ex-field-name";
        name.textContent = field.name;
        label.append(name);
      }
      if (field.type !== "textarea") input.type = field.type === "secret" ? "password" : "text";
      else input.rows = 3;
      input.required = field.required;
      input.autocomplete = "off";
      input.dataset.private = "true";
      input.maxLength = 65536;
      input.placeholder = field.placeholder || "";
      input.setAttribute("autocapitalize", "off");
      input.spellcheck = false;
      group.append(label, input);
      if (field.help) {
        const tip = document.createElement("small");
        tip.id = input.id + "-help";
        tip.textContent = field.help;
        input.setAttribute("aria-describedby", tip.id);
        group.append(tip);
      }
      el("fields").append(group);
    }
  }
  el("send").disabled = false;
}
function structuredValues(spec) {
  // A null-prototype object avoids special property names changing the map.
  const values = Object.create(null);
  if (spec.mode === "template") {
    const allowed = new Set(spec.fields.map((field) => field.name));
    for (const line of el("template").value.split(/\r?\n/)) {
      if (!line.trim()) continue;
      const equal = line.indexOf("=");
      const name = equal < 0 ? "" : line.slice(0, equal).trim();
      if (!allowed.has(name) || Object.hasOwn(values, name))
        throw new Error("Keep each requested field name exactly once, followed by =.");
      values[name] = line.slice(equal + 1);
    }
  } else {
    for (const [index, field] of spec.fields.entries()) {
      const input = el("field-" + index);
      if (!input.checkValidity()) {
        input.reportValidity();
        throw new Error("Complete the required fields.");
      }
      values[field.name] = input.value;
    }
  }
  for (const field of spec.fields) {
    if (!Object.hasOwn(values, field.name) || (field.required && !values[field.name].trim()))
      throw new Error("Fill all required fields and keep every field name.");
  }
  return values;
}
async function upload() {
  const content = info.form
    ? new Blob([JSON.stringify(structuredValues(info.form))], { type: "application/json" })
    : textMode ? new Blob([el("text").value]) : file;
  if (info.form && content.size > 65536)
    throw new Error("Structured responses are limited to 64 KiB.");
  if (!content || content.size > 50000000)
    throw new Error("Choose a payload of up to 50 MB.");
  const locked = info.direction === "share" && el("lock").checked;
  const password = new TextEncoder().encode(locked ? el("pass").value : "");
  if (locked && (el("pass").value.length < 10 || password.length > 72))
    throw new Error("Use at least 10 characters and no more than 72 bytes.");
  status("Uploading " + bytes(content.size) + "…");
  await request("send", new Blob([password, content]), {
    "X-Exchange-Name": encodeURIComponent(info.form ? "response." + info.form.format : textMode ? "message.txt" : file.name),
    "X-Password-Bytes": String(password.length),
  });
  resetData();
  await refresh();
}
async function preview() {
  status("Opening transfer…");
  const res = await request("take", el("unlock").value);
  const blob = await res.blob();
  const name = decodeURIComponent(
    res.headers.get("X-Connector-Exchange-Name") || res.headers.get("X-Exchange-Name") || "transfer.bin",
  );
  el("unlock").value = "";
  resetPasskeyVisibility();
  show("read-form", false);
  show("cancel", false);
  set("name", name);
  set("title", "Transfer opened");
  if (info.once) {
    clearInterval(timer);
    set("time", "Opened");
    set("policy", "Opened");
    set("meta", bytes(blob.size) + " · Local copy");
  }
  set("close", "Close preview");
  set(
    "intro",
    info.once
      ? "This one-time link has been used. Download the file before closing this page."
      : "The preview is available on this page only.",
  );
  objectURL = URL.createObjectURL(blob);
  el("save").href = objectURL;
  el("save").download = name;
  show("view");
  status("");
  if (
    /\.(txt|json|md|csv|log|yaml|yml|toml|ini|py|go|js|css|sh|html|xml)$/i.test(
      name,
    ) &&
    blob.size <= 512000
  ) {
    set("preview", await blob.text());
    show("preview");
    show("copy");
  } else if (/\.(png|jpe?g|webp|gif)$/i.test(name) && blob.size <= 10000000) {
    el("image").src = objectURL;
    el("image").onerror = () => {
      show("image", false);
      status("Preview unavailable. Download the file to view it.");
    };
    show("image");
  } else status("Download the file to open it on your device.");
}
el("drop").onclick = () => el("input").click();
el("input").onchange = (e) => selectFile(e.target.files);
el("drop").ondragover = (e) => {
  e.preventDefault();
  el("drop").classList.add("ex-over");
};
el("drop").ondragleave = () => el("drop").classList.remove("ex-over");
el("drop").ondrop = (e) => {
  e.preventDefault();
  el("drop").classList.remove("ex-over");
  selectFile(e.dataTransfer.files);
};
el("file-tab").onclick = () => tab(false);
el("text-tab").onclick = () => tab(true);
el("text").oninput = () => {
  el("send").disabled = !el("text").value;
};
el("reveal").onclick = () => {
  const hidden = el("text").dataset.private !== "true";
  el("text").dataset.private = String(hidden);
  set("reveal", hidden ? "Show text" : "Hide text");
};
el("template-toggle").onclick = () => {
  const hidden = el("template").dataset.masked !== "true";
  el("template").dataset.masked = String(hidden);
  el("template-toggle").setAttribute("aria-pressed", String(hidden));
  set("template-toggle", hidden ? "Show text" : "Hide text");
};
el("lock").onchange = () => {
  show("pass", el("lock").checked);
  show("warning", !el("lock").checked);
};
el("send").onclick = action(upload);
function resetPasskeyVisibility() {
  el("unlock").type = "password";
  el("unlock-toggle").setAttribute("aria-pressed", "false");
  set("unlock-toggle", "Show");
}
el("unlock-toggle").onclick = () => {
  const reveal = el("unlock").type === "password";
  el("unlock").type = reveal ? "text" : "password";
  el("unlock-toggle").setAttribute("aria-pressed", String(reveal));
  set("unlock-toggle", reveal ? "Hide" : "Show");
};
const redeem = action(async () => {
  el("open").disabled = true;
  try {
    await preview();
  } finally {
    el("open").disabled = false;
  }
});
el("read-form").onsubmit = (event) => {
  event.preventDefault();
  void redeem();
};
el("cancel").onclick = action(async () => {
  await request("cancel");
  finish("Transfer canceled");
});
el("close").onclick = () => finish("Preview closed");
el("create-api-key").onclick = action(async () => {
  if (guest || !info) return;
  const canSend = info.direction === "to_browser" && !info.ready;
  const canReceive = info.direction === "to_shell" && info.ready;
  if (!canSend && !canReceive) return;
  const { transfer } = await (await request(canSend ? "grant_send" : "grant_receive")).json();
  el("api-url").value = new URL(transfer.url, location.origin).href;
  el("api-key").value = transfer.key;
  el("api-key").dataset.action = transfer.action;
  apiRequest = transfer.request || null;
  set("api-help", apiRequest?.body || (canSend ? "Send raw file bytes in the request body." : "Send an empty request and save the raw response."));
  show("api-access");
  status("Your API key is ready. Generating a new key revokes the previous one.");
});
el("copy-api").onclick = action(async () => {
  const field = el("api-key");
  if (!field.value || guest) return;
  const prefix = base.startsWith("/c/") ? "X-Connector-" : "X-";
  const headers = {
    ...(apiRequest?.headers || {}),
    [prefix + "Exchange-Action"]: field.dataset.action,
    [prefix + "Exchange-ID"]: id,
    [prefix + "Exchange-Key"]: field.value,
  };
  if (field.dataset.action === "send")
    headers[prefix + "Exchange-Name"] = "<URL-encoded original filename>";
  await navigator.clipboard.writeText(JSON.stringify({
    url: el("api-url").value,
    method: "POST",
    headers,
    body: apiRequest?.body || (field.dataset.action === "send"
      ? "Raw bytes, not JSON or multipart."
      : "Empty body; save raw response."),
    success_status: apiRequest?.success_status,
    cli_origin: new URL(el("api-url").value).origin + (base.startsWith("/c/") ? base : ""),
    cli_example: apiRequest?.cli_example,
    note: apiRequest?.note,
  }, null, 2));
  status("API details copied. Share them only with trusted recipients.");
});
el("copy-prompt").onclick = action(async () => {
  if (guest || info?.direction !== "to_shell" || !info.ready) return;
  const prompt = [
    "Retrieve this transfer using the Wick Secure Exchange connector.",
    "Transfer ID: " + id,
    "Call receive_file as this Wick account with wait_seconds: 45. Use the returned private file path.",
    "Save the payload directly to the private file I specify. Ask for a destination if I did not provide one.",
    "Keep the contents and key out of chat, stdout, and logs. Report only the outcome.",
  ].join("\n");
  await navigator.clipboard.writeText(prompt);
  status("AI prompt copied without the contents or key.");
});
for (const [button, source] of [
  ["copy", "preview"],
  ["copy-link", "url"],
]) {
  el(button).onclick = action(async () => {
    await navigator.clipboard.writeText(
      el(source).value || el(source).textContent,
    );
    status("Copied.");
  });
}
// Receipt IDs live in the fragment. Moving to another receipt in the same tab
// must not leave the old form or capability in memory.
window.addEventListener("hashchange", () => {
  resetData();
  location.reload();
});
window.addEventListener("pagehide", resetData);
window.addEventListener("pageshow", (e) => {
  if (e.persisted) location.reload();
});
if (!guest && !location.hash && location.pathname === "/c/secure_exchange/") {
  location.replace("/");
} else if (
  id &&
  /^[a-f0-9]{64}$/.test(id) &&
  (!guest || /^[a-f0-9]{64}$/.test(share))
) {
  set("intro", "Checking link…");
  action(refresh)();
} else {
  set("title", id ? "Incomplete link" : "No transfer selected");
  set("intro", "Use the Secure Exchange connector in Wick or MCP to create a link.");
}
