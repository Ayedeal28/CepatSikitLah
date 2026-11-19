"use strict";

// The app listens only on this loopback address. See internal/api Guard for the checks.
const API = "http://127.0.0.1:52880/api";

async function catching() {
  const { enabled = true } = await chrome.storage.local.get("enabled");
  return enabled;
}

// Cookies let the app download files that need you to be logged in.
// They go only to the app on this computer, and the app keeps them in memory only.
async function cookieHeader(url) {
  try {
    const cookies = await chrome.cookies.getAll({ url });
    return cookies.map((c) => `${c.name}=${c.value}`).join("; ");
  } catch {
    return "";
  }
}

async function sendToApp(item) {
  const url = item.finalUrl || item.url;
  const res = await fetch(API + "/add", {
    method: "POST",
    headers: { "Content-Type": "application/json", "X-CSL": "1" },
    body: JSON.stringify({ url, referrer: item.referrer || "", cookie: await cookieHeader(url) }),
  });
  if (!res.ok) {
    const data = await res.json().catch(() => ({}));
    throw new Error(data.error || res.statusText);
  }
}

chrome.downloads.onCreated.addListener(async (item) => {
  const url = item.finalUrl || item.url;
  // blob:, data: and file: downloads only exist inside the browser; leave them alone.
  if (!/^https?:/i.test(url) || !(await catching())) return;
  try {
    await sendToApp(item);
  } catch (e) {
    // App not running or refused the link: the browser just downloads it as usual.
    console.debug("CepatSikitLah: leaving download to the browser:", e.message);
    return;
  }
  try {
    await chrome.downloads.cancel(item.id);
    await chrome.downloads.erase({ id: item.id });
  } catch {
    // Already finished (tiny file): the app has its own copy, nothing to undo.
  }
});
