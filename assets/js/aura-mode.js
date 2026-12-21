// Posta shown inside Aura's cockpit follows the cockpit's light or dark choice,
// which the cockpit keeps in localStorage under "aura.theme". The page loads
// this script only in managed mode, before the first paint, and it acts only
// on the Aura style: a person who picked another style keeps their own mode.
(function () {
  var KEY = "aura.theme"
  var root = document.documentElement

  // The cockpit reads the key the same way (web/src/theme/applyTheme.ts in
  // Aura): exactly "light" or "dark", and anything else, an absent key or
  // unreadable storage, means its default, dark.
  function cockpitMode() {
    try {
      var value = localStorage.getItem(KEY)
      return value === "light" ? "light" : "dark"
    } catch (_) {
      return "dark"
    }
  }

  function apply() {
    if (root.getAttribute("data-theme") !== "aura") return
    root.classList.toggle("dark", cockpitMode() === "dark")
  }

  // ui-settings.js asks for it whenever it applies Gofer's own mode, so the
  // cockpit's keeps winning.
  window.GoferCockpitMode = cockpitMode
  apply()
  // Another tab or frame of the same origin changed it: no reload needed.
  window.addEventListener("storage", function (event) {
    if (event.key === KEY || event.key === null) apply()
  })
})()
