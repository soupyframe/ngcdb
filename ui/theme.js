// SPDX-License-Identifier: AGPL-3.0-only
//
// Applies a saved theme before first paint, so a user who picked a theme
// never sees a flash of the other one. Without a saved choice the OS
// preference (prefers-color-scheme) decides. Loaded synchronously in <head>;
// it is a separate file because the Content-Security-Policy forbids inline
// scripts.
try {
  const t = localStorage.getItem('ngcdb:theme');
  if (t === 'light' || t === 'dark') document.documentElement.dataset.theme = t;
} catch (_) { /* storage unavailable: follow the OS preference */ }
