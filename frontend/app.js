"use strict";

const $ = (s) => document.querySelector(s);
let settings = null;
let lastList = [];
let waitingForSchedule = false;
const rows = new Map(); // id -> <li>

async function api(path, body) {
  const opt = { method: body === undefined ? "GET" : "POST", headers: { "X-CSL": "1" } };
  if (body instanceof ArrayBuffer) {
    opt.body = body;
  } else if (body !== undefined) {
    opt.headers["Content-Type"] = "application/json";
    opt.body = JSON.stringify(body);
  }
  let res;
  try {
    res = await fetch(path, opt);
  } catch (e) {
    throw new Error("Can't reach the app: " + e.message);
  }
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw Object.assign(new Error(data.error || res.statusText), { status: res.status });
  return data;
}

function size(b) {
  if (b == null || b < 0) return "?";
  const u = ["B", "KiB", "MiB", "GiB", "TiB"];
  let i = 0;
  while (b >= 1024 && i < u.length - 1) { b /= 1024; i++; }
  return (i ? b.toFixed(1) : Math.round(b)) + " " + u[i];
}

function eta(left, speed) {
  if (!speed || left <= 0) return "";
  const s = Math.round(left / speed);
  if (s < 60) return s + "s left";
  if (s < 3600) return Math.round(s / 60) + " min left";
  return (s / 3600).toFixed(1) + " h left";
}

let noticeTimer;
function notice(msg, sticky) {
  const n = $("#notice");
  n.textContent = msg;
  n.hidden = !msg;
  clearTimeout(noticeTimer);
  if (msg && !sticky) noticeTimer = setTimeout(() => (n.hidden = true), 6000);
}

// Safety net: a mistake in this page shows a message instead of a button silently doing nothing.
addEventListener("error", (e) => notice("Something went wrong: " + e.message));
addEventListener("unhandledrejection", (e) => notice("Something went wrong: " + (e.reason?.message || e.reason)));

async function act(fn) {
  try {
    await fn();
    await refresh();
  } catch (e) {
    notice(e.message);
  }
}

function metaText(it) {
  const known = it.size > 0;
  if (it.note) return it.note; // "Scanning for viruses..." and other finishing steps
  switch (it.status) {
    case "pending": return "waiting for your OK";
    case "done": return size(it.size) + " · done" + (it.unsafe ? " · kept despite a safety warning" : it.scanned ? " · no threats found" : "");
    case "seeding": return `${size(it.size)} · done · sharing ↑ ${size(it.speed)}/s · gave back ${size(it.uploaded || 0)}`;
    case "error": return "Error: " + it.error;
    case "queued":
      if (it.error) return it.error; // waiting for an automatic retry
      return (known ? size(it.done) + " / " + size(it.size) + " · " : "") +
      (waitingForSchedule ? "waiting for schedule" : "waiting");
    case "paused": return (known ? size(it.done) + " / " + size(it.size) + " · " : "") + "paused";
    default:
      if (!known) return size(it.done) + " · " + size(it.speed) + "/s";
      return [size(it.done) + " / " + size(it.size), size(it.speed) + "/s", eta(it.size - it.done, it.speed)]
        .filter(Boolean).join(" · ");
  }
}

function makeRow(id) {
  const li = $("#row").content.firstElementChild.cloneNode(true);
  li.querySelector(".toggle").onclick = () => {
    const it = lastList.find((x) => x.id === id);
    const running = it && (it.status === "downloading" || it.status === "queued" || it.status === "seeding");
    act(() => api(running ? "/api/pause" : "/api/resume", { id }));
  };
  li.querySelector(".open").onclick = () => act(() => api("/api/open", { id }));
  li.querySelector(".openfile").onclick = async () => {
    const it = lastList.find((x) => x.id === id);
    if (it?.unsafe && !(await sure("Open this file?", it.name + "\n\nYou kept it despite this warning:\n" + it.unsafe, "Open it anyway"))) return;
    act(() => api("/api/open-file", { id }));
  };
  li.querySelector(".vt").onclick = () => act(async () => {
    notice("Working out the file's fingerprint…", true);
    await api("/api/virustotal", { id });
    notice("Opened VirusTotal in your browser. \"No matches found\" means nobody has checked this file there yet.");
  });
  li.querySelector(".decide").onclick = () => openBlocked(id);
  li.querySelector(".relink").onclick = () => openRelink(id);
  li.querySelector(".files").onclick = () => openFiles(id);
  li.querySelector(".remove").onclick = () => askRemove([id]);
  li.querySelector(".pick").onclick = (e) => pick(id, e.target.checked, e.shiftKey);
  li.querySelector(".name").onclick = () => { const it = lastList.find((x) => x.id === id); if (it && it.status === "pending") openAddbox(it); };
  return li;
}

function render(items) {
  lastList = items;
  recordStats(items);
  const list = $("#list");
  const seen = new Set();
  items.forEach((it, i) => {
    seen.add(it.id);
    let li = rows.get(it.id);
    if (!li) { li = makeRow(it.id); rows.set(it.id, li); }
    if (list.children[i] !== li) list.insertBefore(li, list.children[i] || null);
    li.dataset.status = it.status;
    // textContent only: names come from servers and torrents, never trust them as HTML.
    li.querySelector(".name").textContent = it.name || it.url;
    li.querySelector(".name").title = it.path || it.url;
    li.querySelector(".pick").setAttribute("aria-label", "Select " + (it.name || it.url));
    li.querySelector(".meta").textContent = metaText(it);
    const pct = it.status === "done" || it.status === "seeding" ? 100 : it.size > 0 ? Math.min(100, (it.done / it.size) * 100) : 0;
    li.style.setProperty("--p", pct.toFixed(1)); // drives the progress ring
    li.querySelector(".pct").textContent = Math.floor(pct) + "%";
    li.querySelector(".files").hidden = !(it.files && it.files.length > 1);
    li.querySelector(".openfile").hidden = it.status !== "done";
    li.querySelector(".vt").hidden = it.status !== "done" || it.kind === "torrent";
    li.querySelector(".decide").hidden = !it.blocked;
    li.classList.toggle("blocked", !!it.blocked);
    // A new link helps when the old one stopped working: paused, failed, or waiting to retry.
    li.querySelector(".relink").hidden = !(it.kind === "http" && !it.fetched &&
      (it.status === "paused" || it.status === "error" || (it.status === "queued" && it.error)));
    const running = it.status === "downloading" || it.status === "queued" || it.status === "seeding";
    const t = li.querySelector(".toggle");
    t.classList.toggle("play", !running);
    t.title = it.status === "seeding" ? "Stop sharing" : running ? "Pause" : "Resume";
    t.querySelector(".sr").textContent = t.title;
  });
  for (const [id, li] of rows) {
    if (!seen.has(id)) { li.remove(); rows.delete(id); selected.delete(id); }
  }
  $("#empty").hidden = items.length > 0;
  // Bulk buttons only work when there's something for them to act on.
  const has = (...st) => items.some((x) => st.includes(x.status));
  $("#all-resume").disabled = !items.some(canResume);
  $("#all-pause").disabled = !has("downloading", "queued", "seeding");
  $("#all-clear").disabled = !has("done");
  $("#all-remove").disabled = items.length === 0;
  renderSelection();

  const active = items.filter((x) => x.status === "downloading");
  const speed = active.reduce((s, x) => s + x.speed, 0);
  $("#totals").textContent = active.length
    ? `${active.length} downloading · ${size(speed)}/s`
    : items.length ? `${items.length} in list` : "";
}

let refreshing = false;
async function refresh() {
  if (refreshing) return;
  refreshing = true;
  try {
    const data = await api("/api/list");
    settings = data.settings;
    waitingForSchedule = data.waitingForSchedule;
    render(data.items || []);
    if (data.listenError) notice(data.listenError, true);

    $("#clip").hidden = !data.clipboard;
    if (data.clipboard) {
      $("#clip-link").textContent = data.clipboard;
      $("#clip").dataset.link = data.clipboard;
    }
    $("#update").hidden = !data.update;
    if (data.update) $("#update-text").textContent = `Version ${data.update.version} is available.`;
    $("#sched").hidden = !waitingForSchedule;
    if (waitingForSchedule) {
      const days = (settings.days || []).length ? " on " + dayNames(settings.days) : "";
      $("#sched").textContent = `Schedule is on: downloads run between ${settings.from} and ${settings.to}${days}.`;
    }
    autostartOn = !!data.autostart;
    showInstallBanner(data.installed === false);
    maybeOpenAddbox(data.items || []);
    const p = data.power || {};
    if (document.activeElement !== $("#after")) $("#after").value = p.action || "";
    $("#power").hidden = p.seconds === undefined;
    if (p.seconds !== undefined) {
      const what = p.action === "shutdown" ? "Shutting down" : "Going to sleep";
      $("#power-text").textContent = `All downloads finished. ${what} in ${Math.max(0, p.seconds)} seconds.`;
    }
  } catch (e) {
    notice(e.message, true);
  } finally {
    refreshing = false;
  }
}

const DAY_NAMES = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];
function dayNames(days) {
  return [1, 2, 3, 4, 5, 6, 0].filter((d) => days.includes(d)).map((d) => DAY_NAMES[d]).join(", ");
}
let autostartOn = false;

// A [001-100] or [a-z] range after the site name means a batch of numbered files.
const BATCH = /^[a-z]+:\/\/[^/]+\/.*\[(\d+-\d+|[a-z]-[a-z]|[A-Z]-[A-Z])\]/;

async function addLink(link) {
  link = link.trim();
  if (!link) return;
  if (BATCH.test(link) && confirm("This link has a range like [1-10]. Download every file it matches?")) {
    await act(async () => {
      const r = await api("/api/add", { url: link, batch: true });
      notice(`Added ${r.added} downloads` + (r.skipped ? ` (${r.skipped} already in the list)` : "") + ".");
    });
    return;
  }
  await act(() => api("/api/add", { url: link }));
}

async function addTorrentFile(file) {
  if (file.size > 10 * 1024 * 1024) return notice(".torrent file is too big");
  await act(async () => api("/api/add-torrent", await file.arrayBuffer()));
}

// --- add box ---
$("#add").onsubmit = async (e) => {
  e.preventDefault();
  const input = $("#link");
  const link = input.value;
  input.value = "";
  await addLink(link);
};
$("#torrent-file").onchange = async (e) => {
  const f = e.target.files[0];
  e.target.value = "";
  if (f) await addTorrentFile(f);
};

// --- drag and drop links or .torrent files ---
let dragDepth = 0;
addEventListener("dragenter", (e) => { e.preventDefault(); dragDepth++; document.body.classList.add("dragging"); });
addEventListener("dragleave", () => { if (--dragDepth <= 0) { dragDepth = 0; document.body.classList.remove("dragging"); } });
addEventListener("dragover", (e) => e.preventDefault());
addEventListener("drop", async (e) => {
  e.preventDefault();
  dragDepth = 0;
  document.body.classList.remove("dragging");
  for (const f of e.dataTransfer.files) {
    if (f.name.toLowerCase().endsWith(".torrent")) await addTorrentFile(f);
  }
  const text = e.dataTransfer.getData("text/uri-list") || e.dataTransfer.getData("text/plain");
  if (text) for (const line of text.split(/\r?\n/)) if (line && !line.startsWith("#")) await addLink(line);
});

// --- remove ---
function askRemove(ids) {
  const items = lastList.filter((x) => ids.includes(x.id));
  if (!items.length) return;
  const many = items.length > 1;
  const d = $("#confirm-remove");
  $("#r-title").textContent = many ? `Remove ${items.length} downloads?` : "Remove download?";
  const names = items.slice(0, 5).map((x) => (many ? x.name || x.url : x.path || x.name || x.url));
  if (items.length > 5) names.push(`and ${items.length - 5} more`);
  $("#r-name").textContent = names.join("\n");
  $("#r-delete").textContent = many ? "Remove and delete files" : "Remove and delete file";
  $("#r-delete").hidden = !items.some((x) => x.path);
  d.returnValue = "";
  d.onclose = () => {
    if (d.returnValue === "keep" || d.returnValue === "delete") {
      each(items, "/api/remove", { deleteFiles: d.returnValue === "delete" });
    }
  };
  d.showModal();
}

// --- safety popups ---
// sure asks a yes/no question; closing it any other way is a no.
function sure(title, text, yes) {
  const d = $("#sure");
  $("#sure-title").textContent = title;
  $("#sure-text").textContent = text;
  $("#sure-yes").textContent = yes;
  d.returnValue = "";
  d.showModal();
  return new Promise((done) => { d.onclose = () => done(d.returnValue === "yes"); });
}

function openBlocked(id) {
  const it = lastList.find((x) => x.id === id);
  if (!it) return;
  const d = $("#blocked");
  $("#bl-name").textContent = it.path || it.name;
  $("#bl-why").textContent = it.error;
  d.returnValue = "";
  d.onclose = async () => {
    switch (d.returnValue) {
      case "delete": return act(() => api("/api/remove", { id, deleteFiles: true }));
      case "again": return act(() => api("/api/redownload", { id }));
      case "keep":
        if (await sure("Are you really sure?", it.name + "\n\n" + it.error + "\n\nIf it is a virus, opening it can steal your passwords or lock your files.", "Yes, keep it")) {
          act(() => api("/api/keep", { id }));
        }
    }
  };
  d.showModal();
}

// --- dark / light ---
function labelTheme() {
  const b = $("#theme");
  b.title = document.documentElement.dataset.theme === "dark" ? "Switch to light mode" : "Switch to dark mode";
  b.querySelector(".sr").textContent = b.title;
}
$("#theme").onclick = () => {
  const next = document.documentElement.dataset.theme === "dark" ? "light" : "dark";
  try { localStorage.setItem("csl.theme", next); } catch { /* lasts until the app closes */ }
  document.documentElement.dataset.theme = next;
  labelTheme();
};
systemDark.addEventListener("change", labelTheme);
labelTheme();

// --- selecting several downloads ---
const selected = new Set(); // ids
let lastPicked = null; // where a Shift+click range starts

function pick(id, on, range) {
  const ids = lastList.map((x) => x.id);
  const from = range ? ids.indexOf(lastPicked) : -1;
  const to = ids.indexOf(id);
  const span = from < 0 ? [id] : ids.slice(Math.min(from, to), Math.max(from, to) + 1);
  for (const x of span) on ? selected.add(x) : selected.delete(x);
  lastPicked = id;
  renderSelection();
}

function selectAll(on) {
  selected.clear();
  if (on) for (const x of lastList) selected.add(x.id);
  renderSelection();
}

function renderSelection() {
  for (const [id, li] of rows) {
    li.classList.toggle("selected", selected.has(id));
    li.querySelector(".pick").checked = selected.has(id);
  }
  const n = selected.size;
  $("#sel-all").checked = n > 0 && n === lastList.length;
  $("#sel-all").indeterminate = n > 0 && n < lastList.length;
  $("#sel-all").disabled = lastList.length === 0;
  $("#bulk-sel").hidden = n === 0;
  $("#bulk-all").hidden = n > 0;
  $("#sel-count").textContent = n ? n + " selected" : "";
  $("#sel-resume").disabled = !resumable().length;
  $("#sel-pause").disabled = !pickedWith("downloading", "queued", "seeding").length;
}

// A download a safety check stopped only continues through its own warning.
const canResume = (x) => (x.status === "paused" || x.status === "error") && !x.blocked;
const resumable = () => lastList.filter((x) => selected.has(x.id) && canResume(x));
const pickedWith = (...st) => lastList.filter((x) => selected.has(x.id) && st.includes(x.status));

// each runs one action on several downloads; one that fails doesn't stop the rest.
async function each(items, path, body) {
  // Waiting ones first: stopping a running one would start the next in line for a moment.
  const waiting = (x) => (x.status === "queued" ? 0 : 1);
  const errors = [];
  for (const it of [...items].sort((a, b) => waiting(a) - waiting(b))) {
    try { await api(path, { id: it.id, ...body }); } catch (e) { errors.push(`${it.name || it.url}: ${e.message}`); }
  }
  await refresh();
  if (errors.length) notice(errors.length > 1 ? `${errors.length} of ${items.length} failed. ${errors[0]}` : errors[0]);
}

$("#sel-all").onclick = (e) => selectAll(e.target.checked);
$("#sel-clear").onclick = () => selectAll(false);
$("#sel-resume").onclick = () => each(resumable(), "/api/resume");
$("#sel-pause").onclick = () => each(pickedWith("downloading", "queued", "seeding"), "/api/pause");
$("#sel-remove").onclick = () => askRemove([...selected]);
addEventListener("keydown", (e) => {
  // Leave the keys alone while typing or in a dialog.
  if (document.querySelector("dialog[open]") || e.target.closest?.("input:not([type=checkbox]), select, textarea")) return;
  if (e.key === "Escape" && selected.size) selectAll(false);
  if (e.key.toLowerCase() === "a" && (e.ctrlKey || e.metaKey)) { e.preventDefault(); selectAll(true); }
});

// --- copied link and update banners ---
$("#clip-yes").onclick = async () => {
  const link = $("#clip").dataset.link;
  $("#clip").hidden = true;
  await api("/api/clipboard-dismiss", {}).catch(() => {});
  await addLink(link);
};
$("#clip-no").onclick = () => {
  $("#clip").hidden = true;
  act(() => api("/api/clipboard-dismiss", {}));
};
$("#update-get").onclick = () => act(() => api("/api/open-update", {}));

// --- torrent files ---
function openFiles(id) {
  const it = lastList.find((x) => x.id === id);
  if (!it || !it.files) return;
  const skip = new Set(it.skip || []);
  const list = $("#f-list");
  list.replaceChildren();
  it.files.forEach((f, i) => {
    const li = document.createElement("li");
    const label = document.createElement("label");
    const box = document.createElement("input");
    box.type = "checkbox";
    box.checked = !skip.has(i);
    box.dataset.size = f.size;
    box.onchange = updateFilesTotal;
    const p = document.createElement("span");
    p.className = "p";
    p.textContent = f.path; // textContent: torrent file names are untrusted
    p.title = f.path;
    const s = document.createElement("span");
    s.className = "s";
    s.textContent = size(f.size);
    label.append(box, p, s);
    li.append(label);
    list.append(li);
  });
  updateFilesTotal();
  $("#f-error").hidden = true;
  $("#f-save").onclick = async (e) => {
    e.preventDefault();
    const skipNow = [...list.querySelectorAll("input")].flatMap((b, i) => (b.checked ? [] : [i]));
    try {
      await api("/api/torrent-files", { id, skip: skipNow });
      $("#files").close();
      refresh();
    } catch (err) {
      $("#f-error").textContent = err.message;
      $("#f-error").hidden = false;
    }
  };
  $("#files").showModal();
}
function updateFilesTotal() {
  const boxes = [...$("#f-list").querySelectorAll("input")];
  const picked = boxes.filter((b) => b.checked);
  const total = picked.reduce((s, b) => s + Number(b.dataset.size), 0);
  $("#f-total").textContent = `${picked.length} of ${boxes.length} files, ${size(total)}`;
}
$("#f-all").onclick = () => { $("#f-list").querySelectorAll("input").forEach((b) => (b.checked = true)); updateFilesTotal(); };
$("#f-none").onclick = () => { $("#f-list").querySelectorAll("input").forEach((b) => (b.checked = false)); updateFilesTotal(); };

// --- settings ---
function syncSchedInputs() {
  const off = !$("#s-sched").checked;
  $("#s-from").disabled = $("#s-to").disabled = off;
  $("#s-days").disabled = off;
}
$("#s-sched").onchange = syncSchedInputs;
$("#open-settings").onclick = () => {
  if (!settings) return;
  $("#s-dir").value = settings.dir;
  $("#s-conn").value = settings.connections;
  $("#s-max").value = settings.maxActive;
  $("#s-limit").value = settings.speedLimitKB;
  $("#s-sched").checked = settings.schedule;
  $("#s-from").value = settings.from;
  $("#s-to").value = settings.to;
  const days = settings.days || [];
  // No days saved means every day, so show them all ticked.
  $("#s-days").querySelectorAll("input").forEach((b) => (b.checked = !days.length || days.includes(Number(b.value))));
  $("#s-cat").checked = settings.categories;
  $("#s-auto").checked = autostartOn;
  $("#s-resume").checked = !!settings.resumeOnStart;
  $("#s-ask").checked = !settings.skipAddDialog;
  $("#s-scan").checked = !settings.skipScan;
  loadVideoTools();
  $("#s-proxy").value = settings.proxy || "";
  $("#s-seed").value = settings.seedRatio || 0;
  syncSchedInputs();
  $("#s-error").hidden = true;
  $("#settings").showModal();
};
$("#s-browse").onclick = async () => {
  try {
    const r = await api("/api/pick-folder", {});
    if (r.dir) $("#s-dir").value = r.dir;
  } catch (e) {
    showSettingsError(e.message);
  }
};
function showSettingsError(msg) {
  $("#s-error").textContent = msg;
  $("#s-error").hidden = false;
}
$("#s-save").onclick = async (e) => {
  e.preventDefault();
  const form = $("#settings-form");
  if (!form.reportValidity()) return;
  const picked = [...$("#s-days").querySelectorAll("input:checked")].map((b) => Number(b.value));
  if ($("#s-sched").checked && !picked.length) return showSettingsError("Tick at least one day for the schedule.");
  try {
    if ($("#s-auto").checked !== autostartOn) {
      autostartOn = (await api("/api/autostart", { on: $("#s-auto").checked })).on;
    }
    settings = await api("/api/settings", {
      dir: $("#s-dir").value.trim(),
      connections: Number($("#s-conn").value),
      maxActive: Number($("#s-max").value),
      speedLimitKB: Number($("#s-limit").value),
      schedule: $("#s-sched").checked,
      from: $("#s-from").value || settings.from,
      to: $("#s-to").value || settings.to,
      days: picked.length === 7 ? [] : picked, // all seven = every day
      categories: $("#s-cat").checked,
      proxy: $("#s-proxy").value.trim(),
      seedRatio: Number($("#s-seed").value),
      resumeOnStart: $("#s-resume").checked,
      skipAddDialog: !$("#s-ask").checked,
      skipScan: !$("#s-scan").checked,
      ytdlp: settings.ytdlp || "",
    });
    $("#settings").close();
  } catch (err) {
    showSettingsError(err.message);
  }
};

// --- download dialog (IDM's "Download File Info") ---
// A new download waits as "pending" until the user confirms here. The app fills in the
// real name and size while the dialog is open; fields the user typed in are left alone.
let addboxFor = null, addboxEdited = {};
function maybeOpenAddbox(items) {
  const d = $("#addbox");
  if (d.open) {
    const it = items.find((x) => x.id === addboxFor);
    if (!it || it.status !== "pending") { d.close(); addboxFor = null; return; } // removed elsewhere
    fillAddbox(it);
    return;
  }
  if (document.querySelector("dialog[open]")) return; // don't stack on top of another dialog
  const next = items.find((x) => x.status === "pending");
  if (next) openAddbox(next);
}
function fillAddbox(it) {
  if (!addboxEdited.name) $("#ab-name").value = it.name;
  $("#ab-warn").textContent = (it.warnings || []).join("\n");
  $("#ab-warn").hidden = !it.warnings?.length;
  $("#ab-size").textContent = it.size > 0 ? size(it.size) : it.kind === "video" ? "known when it starts" : "checking…";
}
function openAddbox(it) {
  addboxFor = it.id;
  addboxEdited = {};
  $("#ab-link").textContent = it.url || it.name; // textContent: links are untrusted text
  $("#ab-dir").value = "";
  $("#ab-dir").placeholder = settings ? settings.dir + (settings.categories ? " (sorted by type)" : "") : "";
  $("#ab-limit").value = 0;
  $("#ab-sha").value = "";
  $("#ab-noask").checked = false;
  $("#ab-error").hidden = true;
  $("#ab-video").hidden = it.kind !== "video";
  $("#ab-name").disabled = it.kind !== "http"; // torrents and videos name their own files
  fillAddbox(it);
  $("#addbox").showModal();
}
$("#ab-name").oninput = () => (addboxEdited.name = true);
$("#ab-browse").onclick = async () => {
  try {
    const r = await api("/api/pick-folder", {});
    if (r.dir) $("#ab-dir").value = r.dir;
  } catch (e) { showAddboxError(e.message); }
};
function showAddboxError(msg) {
  $("#ab-error").textContent = msg;
  $("#ab-error").hidden = false;
}
async function answerAddbox(start) {
  const id = addboxFor;
  try {
    if ($("#ab-noask").checked && settings) {
      settings = await api("/api/settings", { ...settings, skipAddDialog: true });
    }
    const answer = {
      id, start,
      name: $("#ab-name").disabled ? "" : $("#ab-name").value.trim(),
      dir: $("#ab-dir").value.trim(),
      limitKB: Number($("#ab-limit").value) || 0,
      sha256: $("#ab-sha").value.trim(),
    };
    try {
      await api("/api/confirm", answer);
    } catch (e) {
      if (e.status !== 428) throw e; // 428: risky, the app wants a clear yes first
      if (!(await sure("Do you really want to download this?", e.message, "Yes, download it"))) return;
      await api("/api/confirm", { ...answer, sure: true });
    }
    addboxFor = null;
    $("#addbox").close();
    refresh();
  } catch (e) { showAddboxError(e.message); }
}
$("#ab-start").onclick = () => answerAddbox(true);
$("#ab-later").onclick = () => answerAddbox(false);
$("#ab-cancel").onclick = async () => {
  const id = addboxFor;
  addboxFor = null;
  $("#addbox").close();
  await act(() => api("/api/remove", { id, deleteFiles: false }));
};
$("#addbox").addEventListener("cancel", (e) => { e.preventDefault(); $("#ab-cancel").click(); }); // Esc = Cancel

// --- install banner ---
function showInstallBanner(show) {
  let dismissed = false;
  try { dismissed = localStorage.getItem("csl.noInstall") === "1"; } catch { /* fine */ }
  $("#install").hidden = !show || dismissed;
}
$("#install-yes").onclick = () => act(async () => {
  await api("/api/install", {});
  notice("Installed. Reopening from the Start menu copy…");
});
$("#install-no").onclick = () => {
  try { localStorage.setItem("csl.noInstall", "1"); } catch { /* fine */ }
  $("#install").hidden = true;
};

// --- video tools (settings) ---
async function loadVideoTools() {
  try {
    const t = await api("/api/video-tools");
    $("#vt-status").textContent = t.found
      ? `yt-dlp is ready${t.ffmpeg ? " (with ffmpeg: best quality)" : " (install ffmpeg too for 1080p and higher)"}.`
      : "yt-dlp isn't installed yet.";
    $("#vt-install").textContent = t.found ? "Update yt-dlp and ffmpeg" : "Install yt-dlp and ffmpeg";
  } catch (e) { $("#vt-status").textContent = e.message; }
}
$("#vt-install").onclick = () => act(async () => {
  await api("/api/video-install", {});
  notice("A window opened to install yt-dlp and ffmpeg. Follow it, then reopen Settings.");
});

// --- import links from a text file ---
$("#links-file").onchange = async (e) => {
  const f = e.target.files[0];
  e.target.value = "";
  if (!f) return;
  if (f.size > 1024 * 1024) return notice("That file is too big for a list of links (max 1 MB).");
  const links = (await f.text()).split(/\r?\n/).map((l) => l.trim())
    .filter((l) => /^(https?:\/\/|magnet:\?)/i.test(l)).slice(0, 1000);
  if (!links.length) return notice("No http, https or magnet links found in that file.");
  let added = 0, skipped = 0;
  for (const url of links) {
    try { await api("/api/add", { url, quiet: true }); added++; } catch { skipped++; }
  }
  notice(`Imported ${added} link${added === 1 ? "" : "s"}` + (skipped ? `, ${skipped} skipped (duplicates or not downloadable)` : "") + ".");
  refresh();
};

// --- bulk buttons in the queue header ---
const bulk = (action) => act(() => api("/api/all", { action }));
$("#all-resume").onclick = () => bulk("resume");
$("#all-pause").onclick = () => bulk("pause");
$("#all-clear").onclick = () => bulk("clear-finished");
$("#all-remove").onclick = () => {
  const n = lastList.length;
  if (confirm(`Remove all ${n} download${n === 1 ? "" : "s"} from the list?\n\nRunning ones stop. Files already downloaded stay on your disk.`)) {
    bulk("remove-all");
  }
};

// --- when all done: sleep / shut down ---
$("#after").onchange = () => act(() => api("/api/after", { action: $("#after").value }));
$("#power-cancel").onclick = () => act(() => api("/api/after", { action: "" }));

// --- new link for an expired download ---
function openRelink(id) {
  $("#rl-url").value = "";
  $("#rl-error").hidden = true;
  $("#rl-save").onclick = async (e) => {
    e.preventDefault();
    if (!$("#relink-form").reportValidity()) return;
    $("#rl-save").disabled = true;
    try {
      await api("/api/refresh", { id, url: $("#rl-url").value.trim() });
      $("#relink").close();
      refresh();
    } catch (err) {
      $("#rl-error").textContent = err.message;
      $("#rl-error").hidden = false;
    } finally {
      $("#rl-save").disabled = false;
    }
  };
  $("#relink").showModal();
}

// --- graphs and stats (bottom panel) ---
// One sample per refresh (about 1/s), kept for WINDOW_MS. App numbers come from /api/list,
// which the window polls anyway; all-apps internet use and disk numbers from /api/stats.
const WINDOW_MS = 120_000;
const samples = []; // {t, app, down, up}: ms, bytes/s
const prevDone = new Map(); // id -> bytes done last time, to count this session's bytes
const stats = { peak: 0, sessionBytes: 0, speedSum: 0, speedCount: 0, last: null };

// Each chart: which sample fields it draws, and their CSS class (color).
const charts = {
  app: { series: [{ key: "app", cls: "app", area: true, name: "Download" }] },
  net: { series: [{ key: "down", cls: "down", name: "Download" }, { key: "up", cls: "up", name: "Upload" }] },
};
for (const [id, c] of Object.entries(charts)) {
  c.el = document.querySelector(`[data-chart="${id}"]`);
  c.svg = c.el.querySelector("svg");
  c.tip = c.el.querySelector(".tip");
  c.plot = c.el.querySelector(".plot");
  c.hoverX = null;
  c.plot.addEventListener("mousemove", (e) => { c.hoverX = e.clientX - c.svg.getBoundingClientRect().left; hover(c); });
  c.plot.addEventListener("mouseleave", () => {
    c.hoverX = null;
    c.tip.hidden = true;
    c.svg.querySelector(".hover")?.replaceChildren();
  });
  const toggle = c.el.querySelector(".table-toggle");
  toggle.onclick = () => {
    const wrap = c.el.querySelector(".table-wrap");
    const showTable = wrap.hidden;
    wrap.hidden = !showTable;
    c.plot.hidden = showTable;
    toggle.textContent = showTable ? "Graph" : "Table";
    toggle.setAttribute("aria-pressed", String(showTable));
    if (showTable) fillTable(c); else draw(c);
  };
}

function rate(now, before, key, dt) {
  if (!before || !dt || before[key] === undefined || now[key] === undefined) return 0;
  return Math.max(0, (now[key] - before[key]) / dt); // counters can reset (adapter restart): never negative
}

async function recordStats(items) {
  const t = Date.now();
  let app = 0, active = 0, left = 0;
  for (const it of items) {
    if (it.status === "downloading") { app += it.speed || 0; active++; }
    if ((it.status === "downloading" || it.status === "queued") && it.size > 0) left += Math.max(0, it.size - it.done);
    const before = prevDone.get(it.id);
    // Count only growth seen while the window is open, not what was there before.
    if (before !== undefined && it.done > before) stats.sessionBytes += it.done - before;
    prevDone.set(it.id, it.done);
  }

  let sys = {};
  try { sys = await api("/api/stats"); } catch { /* the graphs keep the app numbers */ }
  const reading = { t, rx: sys.netRx, tx: sys.netTx, tup: sys.torrentUp };
  const dt = stats.last ? (t - stats.last.t) / 1000 : 0;
  const down = rate(reading, stats.last, "rx", dt), up = rate(reading, stats.last, "tx", dt);
  const torrentUp = rate(reading, stats.last, "tup", dt);
  stats.last = reading;

  samples.push({ t, app, down, up });
  while (samples.length && samples[0].t < t - WINDOW_MS) samples.shift();
  stats.peak = Math.max(stats.peak, app);
  if (active) { stats.speedSum += app; stats.speedCount++; }

  const [num, unit] = size(app).split(" ");
  $("#st-now").textContent = num;
  $("#st-now-unit").textContent = unit + "/s";
  drawGauge(app);
  $("#st-peak").textContent = size(stats.peak) + "/s";
  $("#st-avg").textContent = size(stats.speedCount ? Math.round(stats.speedSum / stats.speedCount) : 0) + "/s";
  $("#st-total").textContent = size(stats.sessionBytes);
  const queued = items.filter((x) => x.status === "queued").length;
  $("#st-active").textContent = active + (queued ? ` (+${queued} waiting)` : "");
  $("#st-eta").textContent = app > 0 && left > 0 ? eta(left, app).replace(" left", "") : "–";
  $("#st-disk").textContent = sys.diskFree !== undefined ? size(sys.diskFree) : "–";
  $("#st-torrent").textContent = sys.peers || torrentUp > 0
    ? `↑ ${size(torrentUp)}/s · ${sys.peers || 0} peers` : "no torrents running";
  $("#net-chart").hidden = sys.netRx === undefined; // not available on this system
  $("#net-down").textContent = size(down) + "/s";
  $("#net-up").textContent = size(up) + "/s";

  for (const c of Object.values(charts)) {
    if (c.el.hidden) continue;
    if (c.el.querySelector(".table-wrap").hidden) draw(c); else fillTable(c);
  }
}

// The speedometer: its top end is the session peak rounded up, so a slow line still moves
// the needle and a fast one never pins it.
// The scale also remembers the best speed of the last 7 days, so it doesn't start from
// zero each time the app opens. Storage can be unavailable: the gauge then just uses this session.
const PEAK_KEY = "csl.gaugePeak", WEEK = 7 * 24 * 3600 * 1000;
function savedPeak() {
  try {
    const p = JSON.parse(localStorage.getItem(PEAK_KEY) || "null");
    return p && Date.now() - p.at < WEEK ? p.v : 0;
  } catch { return 0; }
}
let rememberedPeak = savedPeak();
function drawGauge(speed) {
  if (stats.peak > rememberedPeak) {
    rememberedPeak = stats.peak;
    try { localStorage.setItem(PEAK_KEY, JSON.stringify({ v: rememberedPeak, at: Date.now() })); } catch { /* fine */ }
  }
  const top = niceMax(Math.max(rememberedPeak, stats.peak, speed));
  const frac = Math.min(1, speed / top);
  $("#g-arc").setAttribute("stroke-dasharray", `${(frac * 100).toFixed(1)} 100`);
  $("#g-needle").style.transform = `rotate(${(frac * 180 - 90).toFixed(1)}deg)`;
  [0, 0.25, 0.5, 0.75, 1].forEach((f, i) => { $("#g-t" + i).textContent = short(top * f); });
  $("#gauge").setAttribute("aria-label", `Download speed ${size(speed)}/s of a ${size(top)}/s scale`);
}

// short is size() without the unit name: "5" or "12.5", for the tight gauge ticks.
function short(b) {
  if (b === 0) return "0";
  const s = size(b).split(" ");
  return s[0].replace(/\.0$/, "") + (s[1] === "B" ? "" : s[1][0]);
}

// niceMax rounds up to 1, 2 or 5 of a byte unit, so grid labels read like "2.0 MiB".
function niceMax(v) {
  v = Math.max(v, 64 * 1024);
  let unit = 1;
  while (v / unit >= 1024) unit *= 1024;
  const step = [1, 2, 5, 10, 20, 50, 100, 200, 500, 1000].find((s) => s >= v / unit);
  return step * unit;
}

function draw(c) {
  const w = c.svg.clientWidth, h = c.svg.clientHeight;
  if (!w || !h) return;
  const x0 = 58, x1 = w - 2, y0 = 6, y1 = h - 17;
  const now = Date.now();
  const top = niceMax(Math.max(0, ...samples.flatMap((s) => c.series.map((se) => s[se.key]))));
  const X = (t) => x0 + (1 - (now - t) / WINDOW_MS) * (x1 - x0);
  const Y = (v) => y1 - (v / top) * (y1 - y0);
  c.geom = { X, Y, y0, y1 };

  let out = "";
  for (const f of [0, 0.5, 1]) {
    const y = Y(top * f).toFixed(1);
    out += `<line class="grid" x1="${x0}" x2="${x1}" y1="${y}" y2="${y}"/>`;
    out += `<text class="axis" x="${x0 - 6}" y="${y}" dy="4" text-anchor="end">${size(top * f)}/s</text>`;
  }
  out += `<text class="axis" x="${x0}" y="${h - 2}">2 min ago</text>`;
  out += `<text class="axis" x="${(x0 + x1) / 2}" y="${h - 2}" text-anchor="middle">1 min</text>`;
  out += `<text class="axis" x="${x1}" y="${h - 2}" text-anchor="end">now</text>`;
  if (samples.length > 1) {
    for (const se of c.series) {
      const pts = samples.map((s) => `${X(s.t).toFixed(1)},${Y(s[se.key]).toFixed(1)}`);
      if (se.area) {
        out += `<path class="area ${se.cls}" d="M${X(samples[0].t).toFixed(1)},${y1} L${pts.join(" L")} L${X(samples.at(-1).t).toFixed(1)},${y1} Z"/>`;
      }
      out += `<path class="line ${se.cls}" d="M${pts.join(" L")}"/>`;
    }
  }
  out += `<g class="hover"></g>`;
  c.svg.innerHTML = out; // only numbers and our own labels, never names from servers
  if (c.hoverX !== null) hover(c);
}

// Hover: crosshair, a dot per line, and a tooltip with every value at that second.
function hover(c) {
  if (!c.geom || !samples.length) return;
  let best = samples[0];
  for (const s of samples) if (Math.abs(c.geom.X(s.t) - c.hoverX) < Math.abs(c.geom.X(best.t) - c.hoverX)) best = s;
  const x = c.geom.X(best.t);
  let marks = `<line class="cross" x1="${x}" x2="${x}" y1="${c.geom.y0}" y2="${c.geom.y1}"/>`;
  for (const se of c.series) marks += `<circle class="dot ${se.cls}" cx="${x}" cy="${c.geom.Y(best[se.key])}" r="4"/>`;
  c.svg.querySelector(".hover").innerHTML = marks;
  const values = c.series.map((se) => (c.series.length > 1 ? se.name + " " : "") + size(best[se.key]) + "/s");
  c.tip.textContent = `${new Date(best.t).toLocaleTimeString()} · ${values.join(" · ")}`;
  c.tip.hidden = false;
  const half = c.tip.offsetWidth / 2;
  c.tip.style.left = Math.min(Math.max(x, half), c.plot.clientWidth - half) + "px";
}

// Table view: the same numbers as text, for screen readers or anyone who prefers it.
function fillTable(c) {
  const body = c.el.querySelector("tbody");
  body.replaceChildren(...[...samples].reverse().map((s) => {
    const tr = document.createElement("tr");
    for (const text of [new Date(s.t).toLocaleTimeString(), ...c.series.map((se) => size(s[se.key]) + "/s")]) {
      const td = document.createElement("td");
      td.textContent = text;
      tr.append(td);
    }
    return tr;
  }));
}
addEventListener("resize", () => Object.values(charts).forEach(draw));

refresh();
setInterval(refresh, 1000);
$("#link").focus();
