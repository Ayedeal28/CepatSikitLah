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
  if (!res.ok) throw new Error(data.error || res.statusText);
  return data;
}

function size(b) {
  if (b == null || b < 0) return "?";
  const u = ["B", "KiB", "MiB", "GiB", "TiB"];
  let i = 0;
  while (b >= 1024 && i < u.length - 1) { b /= 1024; i++; }
  return (i ? b.toFixed(1) : b) + " " + u[i];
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
  switch (it.status) {
    case "done": return size(it.size) + " · done";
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
    const running = it && (it.status === "downloading" || it.status === "queued");
    act(() => api(running ? "/api/pause" : "/api/resume", { id }));
  };
  li.querySelector(".open").onclick = () => act(() => api("/api/open", { id }));
  li.querySelector(".openfile").onclick = () => act(() => api("/api/open-file", { id }));
  li.querySelector(".relink").onclick = () => openRelink(id);
  li.querySelector(".files").onclick = () => openFiles(id);
  li.querySelector(".remove").onclick = () => askRemove(id);
  return li;
}

function render(items) {
  lastList = items;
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
    li.querySelector(".meta").textContent = metaText(it);
    const pct = it.status === "done" ? 100 : it.size > 0 ? Math.min(100, (it.done / it.size) * 100) : 0;
    li.querySelector(".fill").style.width = pct + "%";
    li.querySelector(".files").hidden = !(it.files && it.files.length > 1);
    li.querySelector(".openfile").hidden = it.status !== "done";
    // A new link helps when the old one stopped working: paused, failed, or waiting to retry.
    li.querySelector(".relink").hidden = !(it.kind === "http" &&
      (it.status === "paused" || it.status === "error" || (it.status === "queued" && it.error)));
    const running = it.status === "downloading" || it.status === "queued";
    const t = li.querySelector(".toggle");
    t.classList.toggle("play", !running);
    t.title = running ? "Pause" : "Resume";
    t.querySelector(".sr").textContent = t.title;
  });
  for (const [id, li] of rows) {
    if (!seen.has(id)) { li.remove(); rows.delete(id); }
  }
  $("#empty").hidden = items.length > 0;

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
function askRemove(id) {
  const it = lastList.find((x) => x.id === id);
  if (!it) return;
  const d = $("#confirm-remove");
  $("#r-name").textContent = it.path || it.name || it.url;
  d.querySelector('[value=delete]').hidden = !it.path;
  d.returnValue = "";
  d.onclose = () => {
    if (d.returnValue === "keep" || d.returnValue === "delete") {
      act(() => api("/api/remove", { id, deleteFiles: d.returnValue === "delete" }));
    }
  };
  d.showModal();
}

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
  $("#s-proxy").value = settings.proxy || "";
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
    });
    $("#settings").close();
  } catch (err) {
    showSettingsError(err.message);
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

refresh();
setInterval(refresh, 1000);
$("#link").focus();
