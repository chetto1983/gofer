// oauth-tab.js runs in every Gofer page. Google refuses to be framed, and
// Gofer may run in a frame, so a Google sign-in opens in a tab of its own
// (openGoogleConsentInTab) and ends on /settings/accounts?oauth_tab=1. That
// page tells the other Gofer pages of the browser, on the gofer-accounts
// channel, which page the sign-in ends on, then closes itself. The page that
// started the sign-in goes there, as it would have after a sign-in in the
// same tab; any other Gofer page, one mid-compose say, stays.
(function () {
  var startedConsent = false

  function openChannel() {
    return typeof BroadcastChannel === "function" ? new BroadcastChannel("gofer-accounts") : null
  }

  function ownPath(value) {
    return typeof value === "string" && value.charAt(0) === "/" && value.charAt(1) !== "/" && value.charAt(1) !== "\\"
  }

  // Outlook and IMAP sign in where they are; only Google needs the tab. This
  // only prepares the form, which a page may show long before it is used.
  window.openGoogleConsentInTab = function (form, provider) {
    if (provider !== "gmail") return
    form.target = "_blank"
    var flag = document.createElement("input")
    flag.type = "hidden"
    flag.name = "oauth_tab"
    flag.value = "1"
    form.appendChild(flag)
  }

  // The person started a sign-in. Scripts send these forms with
  // requestSubmit(), since submit() fires no submit event.
  function noteConsentForm(event) {
    var field = event.target && event.target.elements && event.target.elements.oauth_tab
    if (field && field.value === "1") startedConsent = true
  }

  function land(page) {
    var channel = openChannel()
    if (channel) {
      channel.postMessage({ type: "accounts-changed", target: page.getAttribute("data-oauth-tab-return") })
      channel.close()
    }
    window.close()
    // A browser closes only tabs a script may close; any other says so.
    setTimeout(function () {
      var closing = page.querySelector("[data-oauth-tab-closing]")
      var fallback = page.querySelector("[data-oauth-tab-fallback]")
      if (closing) closing.hidden = true
      if (fallback) fallback.hidden = false
    }, 500)
  }

  function listen() {
    var channel = openChannel()
    if (!channel) return
    document.addEventListener("submit", noteConsentForm, true)
    channel.onmessage = function (event) {
      var data = event.data
      if (!startedConsent || !data || data.type !== "accounts-changed" || !ownPath(data.target)) return
      goferNav.assign(data.target)
    }
  }

  function start() {
    var page = document.querySelector("[data-oauth-tab-landing]")
    if (page) land(page)
    else listen()
  }

  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", start)
  else start()
})()
