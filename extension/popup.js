"use strict";

const status = document.getElementById("status");
const box = document.getElementById("enabled");

chrome.storage.local.get("enabled").then(({ enabled = true }) => (box.checked = enabled));
box.onchange = () => chrome.storage.local.set({ enabled: box.checked });

fetch("http://127.0.0.1:52880/api/ping", { headers: { "X-CSL": "1" } })
  .then((r) => r.json())
  .then((d) => {
    if (d.app !== "CepatSikitLah") throw new Error();
    status.textContent = "Connected to the app";
    status.className = "ok";
  })
  .catch(() => {
    status.textContent = "App is not running";
    status.className = "bad";
  });
