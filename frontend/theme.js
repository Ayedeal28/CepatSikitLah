"use strict";
// Loaded in <head> so the right theme is there before the first paint.
// Follows Windows until the user picks one with the sun/moon button.
const systemDark = matchMedia("(prefers-color-scheme: dark)");
function savedTheme() {
  try { return localStorage.getItem("csl.theme"); } catch { return null; }
}
function applyTheme() {
  const saved = savedTheme();
  document.documentElement.dataset.theme = saved === "dark" || saved === "light" ? saved : systemDark.matches ? "dark" : "light";
}
applyTheme();
systemDark.addEventListener("change", applyTheme);
