"use strict";

// The app listens only on this loopback address. See internal/api Guard for the checks.
const API = "http://127.0.0.1:52880/api";

// Small files gain nothing from the app, so they stay in the browser.
const DEFAULT_MIN_MB = 5;

// shouldCatch decides from the size the browser already knows (Content-Length).
// Unknown size (-1 or 0) goes to the app: those are often big streamed files.
function shouldCatch(totalBytes, minMB) {
  if (!(totalBytes > 0)) return true;
  return totalBytes >= minMB * 1024 * 1024;
}

async function catching(item) {
  const { enabled = true, minMB = DEFAULT_MIN_MB } = await chrome.storage.local.get(["enabled", "minMB"]);
  return enabled && shouldCatch(item.totalBytes ?? item.fileSize, minMB);
}

// Cookies let the app download files that need you to be logged in. They go only to the
// app on this computer, which keeps them encrypted until that download finishes.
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
    // check: the app asks the server first and refuses web pages and errors, so we only
    // cancel the browser's download when the app can really take it.
    body: JSON.stringify({ url, referrer: item.referrer || "", cookie: await cookieHeader(url), check: true }),
  });
  // 409: the app already has this link, so the browser's copy isn't needed.
  if (!res.ok && res.status !== 409) {
    const data = await res.json().catch(() => ({}));
    throw new Error(data.error || res.statusText);
  }
}

chrome.downloads.onCreated.addListener(async (item) => {
  const url = item.finalUrl || item.url;
  // Private windows stay private: never put their downloads in the app's saved list.
  if (item.incognito) return;
  // blob:, data: and file: downloads only exist inside the browser; leave them alone.
  if (!/^https?:/i.test(url) || !(await catching(item))) return;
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

// Right-click "Download with CepatSikitLah", like IDM's menu: on a link, a video or audio
// element, or the page itself (a YouTube page: the app downloads its video with yt-dlp).
const MENU = "csl-download";
chrome.runtime.onInstalled.addListener(() => {
  chrome.contextMenus.create({
    id: MENU,
    title: "Download with CepatSikitLah",
    contexts: ["link", "video", "audio", "page"],
  });
});

chrome.contextMenus.onClicked.addListener(async (info, tab) => {
  if (info.menuItemId !== MENU || tab?.incognito) return;
  const url = info.linkUrl || info.srcUrl || info.pageUrl;
  if (!/^https?:/i.test(url || "")) return flash("✕", "Only http(s) links can be sent to the app");
  try {
    const res = await fetch(API + "/add", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-CSL": "1" },
      body: JSON.stringify({ url, referrer: info.pageUrl || "", cookie: await cookieHeader(url) }),
    });
    if (!res.ok && res.status !== 409) {
      const data = await res.json().catch(() => ({}));
      throw new Error(data.error || res.statusText);
    }
    flash("✓", "Sent to CepatSikitLah");
  } catch (e) {
    flash("!", "CepatSikitLah: " + (e.message.includes("fetch") ? "the app isn't running" : e.message));
  }
});

// flash shows a short result on the extension's toolbar icon.
function flash(text, title) {
  chrome.action.setBadgeText({ text });
  chrome.action.setTitle({ title });
  setTimeout(() => {
    chrome.action.setBadgeText({ text: "" });
    chrome.action.setTitle({ title: "CepatSikitLah Downloader" });
  }, 4000);
}
