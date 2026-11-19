"use strict";

const status = document.getElementById("status");
const box = document.getElementById("enabled");

const minMB = document.getElementById("minMB");

chrome.storage.local.get(["enabled", "minMB"]).then(({ enabled = true, minMB: mb = 5 }) => {
  box.checked = enabled;
  minMB.value = mb;
  minMB.disabled = !enabled;
});
box.onchange = () => {
  chrome.storage.local.set({ enabled: box.checked });
  minMB.disabled = !box.checked;
};
minMB.onchange = () => {
  const mb = Math.max(0, Math.round(Number(minMB.value) || 0));
  minMB.value = mb;
  chrome.storage.local.set({ minMB: mb });
};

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
