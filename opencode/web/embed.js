// Injected by the OpenCode Home Assistant add-on into the proxied OpenCode
// web app. Adds a small side tab that opens the add-on's connection manager.
(function () {
  "use strict";

  if (document.getElementById("opencode-addon-manage")) return;

  var managePath = "/_opencode/";
  try {
    var current = document.currentScript;
    if (current && current.src) {
      // .../<ingress-prefix>/_opencode/embed.js -> .../<ingress-prefix>/_opencode/
      managePath = new URL("./", current.src).pathname;
    }
  } catch (_) {}

  var german = (navigator.language || "").toLowerCase().indexOf("de") === 0;
  var label = german ? "OpenCode-Verbindung verwalten" : "Manage OpenCode connection";

  var style = document.createElement("style");
  style.setAttribute("data-opencode-addon", "manage-style");
  style.textContent = [
    "#opencode-addon-manage {",
    "  position: fixed; right: 0; top: 42%; z-index: 2147483646;",
    "  display: flex; align-items: center; justify-content: center;",
    "  box-sizing: border-box; width: 34px; height: 48px; padding: 0;",
    "  color: #f8fafc; background: rgba(15, 23, 42, 0.8);",
    "  border: 1px solid rgba(255, 255, 255, 0.2); border-right: 0;",
    "  border-radius: 11px 0 0 11px;",
    "  box-shadow: -5px 8px 20px -10px rgba(0, 0, 0, 0.65);",
    "  backdrop-filter: blur(8px); -webkit-backdrop-filter: blur(8px);",
    "  cursor: pointer; text-decoration: none; opacity: 0.62;",
    "  transition: opacity 140ms ease, width 140ms ease, background 140ms ease;",
    "  -webkit-tap-highlight-color: transparent;",
    "}",
    "#opencode-addon-manage:hover, #opencode-addon-manage:focus-visible {",
    "  opacity: 1; width: 40px; background: rgba(15, 23, 42, 0.96); outline: none;",
    "}",
    "#opencode-addon-manage:focus-visible { box-shadow: 0 0 0 2px #38bdf8, -5px 8px 20px -10px rgba(0, 0, 0, 0.65); }",
    "#opencode-addon-manage svg { width: 17px; height: 17px; flex: 0 0 auto; pointer-events: none; }",
    "@media (prefers-reduced-motion: reduce) { #opencode-addon-manage { transition: none; } }",
  ].join("\n");
  (document.head || document.documentElement).appendChild(style);

  var button = document.createElement("a");
  button.id = "opencode-addon-manage";
  button.href = managePath;
  button.title = label;
  button.setAttribute("aria-label", label);
  button.innerHTML =
    '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">' +
    '<path d="M4 7h10"/><path d="M18 7h2"/><circle cx="16" cy="7" r="2"/>' +
    '<path d="M4 17h2"/><path d="M10 17h10"/><circle cx="8" cy="17" r="2"/>' +
    "</svg>";
  (document.body || document.documentElement).appendChild(button);
})();
