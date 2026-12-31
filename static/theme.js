// Apply persisted theme before first paint to prevent light/dark FOUC (CSP-safe external script).
(() => {
  try {
    const saved = localStorage.getItem("notes-theme");
    if (saved === "light" || saved === "dark") {
      document.documentElement.setAttribute("data-theme", saved);
    }
  } catch (_) {}
})();
