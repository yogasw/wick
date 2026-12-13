"use strict";
const el = (id) => document.getElementById("ex-" + id);
const base = document.getElementById("exchange").dataset.base;
const guest = location.pathname.endsWith("/open");
const [initial, share] = location.hash.slice(1).split(".");
let id = initial;
let info,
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
    throw new Error("Tidak bisa menghubungi API Secure Exchange. Coba muat ulang halaman.");
  }
  if (res.type === "opaqueredirect" || res.redirected || (res.status >= 300 && res.status < 400))
    throw new Error("Akses ke API dialihkan. Masuk kembali ke akses domain Wick, lalu buka ulang tautannya.");
  if (!res.ok)
    throw new Error(
      {
        400: "Periksa pengaturan dan batas kiriman aktif.",
        401: "Sesi berakhir. Muat ulang untuk masuk lagi ke Wick.",
        403: "Kata sandi salah atau akses ditolak.",
        404: "Kiriman sudah diambil, kedaluwarsa, atau tidak tersedia.",
        409: "Kiriman berubah. Muat ulang halaman.",
        410: "Kiriman ini sudah diambil.",
        413: "Ukuran maksimal 50 MB.",
        429: "Server sibuk. Coba lagi sebentar.",
      }[res.status] || "Transfer gagal. Periksa koneksi dan coba lagi.",
    );
  return res;
}
function countdown() {
  const seconds = Math.ceil((Date.parse(info.expires) - Date.now()) / 1000);
  if (seconds <= 0) {
    finish("Waktu akses berakhir.");
    return;
  }
  const duration =
    seconds >= 86400
      ? Math.ceil(seconds / 86400) + " hari"
      : seconds >= 3600
        ? Math.ceil(seconds / 3600) + " jam"
        : Math.floor(seconds / 60) +
          ":" +
          String(seconds % 60).padStart(2, "0");
  set("time", "Sisa " + duration);
  el("time").title = new Date(info.expires).toLocaleString("id-ID");
}
function resetData() {
  if (objectURL) URL.revokeObjectURL(objectURL);
  objectURL = null;
  el("image").removeAttribute("src");
  el("save").removeAttribute("href");
  set("preview", "");
  for (const field of ["input", "text", "pass", "unlock", "url", "api-url", "api-key"])
    el(field).value = "";
  show("api-access", false);
  file = null;
  info = null;
  clearInterval(timer);
  clearTimeout(poll);
}
function finish(message) {
  resetData();
  for (const key of ["write", "read", "link", "command", "cancel", "time"])
    show(key, false);
  show("new", !guest);
  set("title", message);
  set("intro", "Data pratinjau sudah dibersihkan dari halaman ini.");
  status("");
}
function command() {
  show("command", !guest && info.direction !== "share");
  const canReceive = !guest && info.direction === "to_shell" && info.ready;
  show("copy-prompt", canReceive);
  show("create-api-key", canReceive);
  set(
    "code",
    info.writer
      ? 'wick-exchange receive ' + id + ' ./kiriman.bin --transfer-key-file "$KEY_FILE"'
      : "cat ./laporan.pdf | wick-exchange send " + id + " laporan.pdf",
  );
}
async function refresh() {
  info = await (await request("info")).json();
  clearInterval(timer);
  timer = setInterval(countdown, 1000);
  countdown();
  if (!info) return;
  show("start", false);
  show("options", false);
  show("cancel", !guest);
  show("new", !guest);
  const sharing = info.direction === "share";
  set(
    "note",
    (info.once ? "Sekali baca" : "Baca berulang") +
      " · " +
      (sharing || guest ? "Via tautan" : "Hanya akunmu"),
  );
  command();
  status("");
  if (info.writer && info.ready) {
    show("write", false);
    set("title", "Kiriman siap");
    set("intro", info.name + " · " + bytes(info.size));
    if (info.public) {
      el("url").value = new URL(info.public, location.origin).href;
      show("link");
      status(
        info.locked
          ? "Kirim kata sandi melalui saluran terpisah."
          : "Bagikan hanya kepada penerima yang kamu percaya.",
      );
    } else {
      status("Gunakan Salin prompt AI untuk meminta kunci baca sementara.");
      el("command").open = true;
    }
    return;
  }
  if (info.writer) {
    set("title", sharing ? "Bagikan lewat tautan" : "Kirim ke terminal");
    set(
      "intro",
      sharing
        ? "Pilih file atau teks. Tautan acak dibuat setelah unggahan selesai."
        : "Kirim langsung ke terminal Wick milikmu tanpa menempelkan isi ke chat.",
    );
    show("write");
    show("protect", sharing);
    set("send", sharing ? "Buat tautan" : "Kirim ke terminal");
    return;
  }
  if (!info.ready) {
    set("title", "Menunggu kiriman");
    set("intro", "Kiriman muncul otomatis saat unggahan terminal selesai.");
    el("command").open = true;
    poll = setTimeout(action(refresh), 3000);
    return;
  }
  show("command", false);
  show("read");
  set("title", "Kiriman untukmu");
  set(
    "intro",
    info.once
      ? "Hanya bisa diambil sekali. Simpan file sebelum menutup halaman."
      : "Kamu bisa membuka kembali kiriman sampai masa berlakunya habis.",
  );
  show("unlock", info.locked);
  set(
    "name",
    info.name ||
      (info.locked ? "Kiriman dengan kata sandi" : "Kiriman pribadi"),
  );
  set(
    "meta",
    bytes(info.size) + " · " + new Date(info.expires).toLocaleString("id-ID"),
  );
  set("open", info.once ? "Ambil sekali & buka" : "Buka kiriman");
}
function selectFile(files) {
  file = files.length === 1 ? files[0] : null;
  if (file && file.size > 50000000) file = null;
  set("file-name", file?.name || "Pilih atau seret file ke sini");
  set(
    "size",
    file
      ? bytes(file.size) + " · Klik untuk mengganti"
      : "Satu file hingga 50 MB",
  );
  status(file ? "" : "Pilih satu file maksimal 50 MB.", !file);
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
async function upload() {
  const content = textMode ? new Blob([el("text").value]) : file;
  if (!content || content.size > 50000000)
    throw new Error("Pilih data maksimal 50 MB.");
  const locked = info.direction === "share" && el("lock").checked;
  const password = new TextEncoder().encode(locked ? el("pass").value : "");
  if (locked && (el("pass").value.length < 10 || password.length > 72))
    throw new Error("Gunakan minimal 10 karakter dan maksimal 72 byte.");
  status("Mengirim " + bytes(content.size) + "…");
  await request("send", new Blob([password, content]), {
    "X-Exchange-Name": encodeURIComponent(textMode ? "pesan.txt" : file.name),
    "X-Password-Bytes": String(password.length),
  });
  resetData();
  await refresh();
}
async function preview() {
  status("Mengambil kiriman…");
  const res = await request("take", el("unlock").value);
  const blob = await res.blob();
  const name = decodeURIComponent(
    res.headers.get("X-Connector-Exchange-Name") || res.headers.get("X-Exchange-Name") || "transfer.bin",
  );
  el("unlock").value = "";
  show("unlock", false);
  show("open", false);
  show("cancel", false);
  set("name", name);
  set("title", "Kiriman diterima");
  if (info.once) {
    clearInterval(timer);
    set("time", "✓ Sudah diambil");
    set("meta", bytes(blob.size) + " · Salinan lokal");
  }
  set("close", "Tutup pratinjau");
  set(
    "intro",
    info.once
      ? "Tautan sekali baca sudah digunakan. Unduh sebelum menutup halaman."
      : "Pratinjau hanya tersedia di halaman ini.",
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
      status("Pratinjau tidak tersedia. Unduh file untuk membukanya.");
    };
    show("image");
  } else status("Unduh file untuk membukanya di perangkatmu.");
}
for (const btn of document.querySelectorAll("[data-mode]")) {
  btn.onclick = action(async () => {
    const rec = await (
      await request("create", null, {
        "X-Exchange-Direction": btn.dataset.mode,
        "X-Exchange-TTL": el("ttl").value,
        "X-Exchange-Repeat": String(el("access").value === "repeat"),
      })
    ).json();
    id = rec.id;
    history.replaceState(null, "", rec.link);
    await refresh();
  });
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
  set("reveal", hidden ? "Tampilkan teks" : "Sembunyikan teks");
};
el("lock").onchange = () => {
  show("pass", el("lock").checked);
  show("warning", !el("lock").checked);
};
el("send").onclick = action(upload);
el("open").onclick = action(preview);
el("cancel").onclick = action(async () => {
  await request("cancel");
  finish("Kiriman dibatalkan");
});
el("close").onclick = () => finish("Pratinjau ditutup");
el("create-api-key").onclick = action(async () => {
  if (guest || info?.direction !== "to_shell" || !info.ready) return;
  const { transfer } = await (await request("grant_receive")).json();
  el("api-url").value = new URL(transfer.url, location.origin).href;
  el("api-key").value = transfer.key;
  show("api-access");
  status("Kunci ambil siap. Membuat kunci baru membatalkan kunci sebelumnya.");
});
el("copy-api").onclick = action(async () => {
  const key = el("api-key").value;
  if (!key || guest) return;
  const prefix = base.startsWith("/c/") ? "X-Connector-" : "X-";
  await navigator.clipboard.writeText(JSON.stringify({
    url: el("api-url").value,
    method: "POST",
    headers: {
      [prefix + "Exchange-Action"]: "take",
      [prefix + "Exchange-ID"]: id,
      [prefix + "Exchange-Key"]: key,
    },
  }, null, 2));
  status("Detail API disalin. Bagikan hanya kepada penerima yang dipercaya.");
});
el("copy-prompt").onclick = action(async () => {
  if (guest || info?.direction !== "to_shell" || !info.ready) return;
  const prompt = [
    "Ambil kiriman dari connector Wick Secure Exchange.",
    "ID kiriman: " + id,
    "Gunakan grant_receive dari akun Wick ini dan jalankan wick-exchange receive dengan kunci sementara.",
    "Simpan langsung ke file privat yang aku tentukan. Jika tujuan belum disebutkan, tanyakan dulu.",
    "Jangan tampilkan isi file atau kunci di chat, stdout, atau log. Laporkan status saja.",
  ].join("\n");
  await navigator.clipboard.writeText(prompt);
  status("Prompt AI disalin tanpa isi kiriman atau kunci.");
});
for (const [button, source] of [
  ["copy", "preview"],
  ["copy-code", "code"],
  ["copy-link", "url"],
]) {
  el(button).onclick = action(async () => {
    await navigator.clipboard.writeText(
      el(source).value || el(source).textContent,
    );
    status("Berhasil disalin.");
  });
}
window.addEventListener("pagehide", resetData);
window.addEventListener("pageshow", (e) => {
  if (e.persisted) location.reload();
});
if (guest) {
  set("title", "Buka kiriman");
  set("intro", "Memeriksa tautan…");
}
if (
  id &&
  /^[a-f0-9]{64}$/.test(id) &&
  (!guest || /^[a-f0-9]{64}$/.test(share))
) {
  action(refresh)();
} else if (guest) {
  finish("Tautan tidak lengkap");
} else {
  show("options");
  show("start");
}
