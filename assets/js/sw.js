// The worker is registered at <base path>/sw.js, so its scope names the path
// Gofer is served under, "" at the root. withBase puts it on a root path once.
var BASE = new URL(self.registration.scope).pathname.replace(/\/$/, "")
function withBase(path) {
  if (path.charAt(0) !== "/" || path.charAt(1) === "/" || path === BASE || path.indexOf(BASE + "/") === 0) return path
  return BASE + path
}
importScripts(BASE + "/assets/js/notification-avatar.js")

// This worker only handles notifications, so updates can activate while a
// Gofer tab remains open without changing its page or network requests.
self.addEventListener("install", function (event) {
  event.waitUntil(self.skipWaiting())
})

self.addEventListener("push", function (event) {
  var data = {}
  if (event.data) {
    try { data = event.data.json() || {} } catch (_) { data = { body: event.data.text() } }
  }

  var title = data.title || "Gofer"
  var icon = withBase(data.icon || data.avatar_url || "/assets/logo.png")
  var options = {
    body: typeof data.body === "string" ? data.body : "New notification",
    icon: icon,
    badge: withBase("/assets/logo.png"),
    tag: data.tag || "gofer-notification",
    data: {
      url: withBase(data.url || "/"),
      folderID: data.folder_id || "",
    },
  }

  event.waitUntil(self.GoferNotificationAvatar.render(icon, typeof data.initials === "string" ? data.initials : "").then(function (circularIcon) {
    options.icon = circularIcon
    return self.registration.showNotification(title, options)
  }))
})

self.addEventListener("notificationclick", function (event) {
  event.notification.close()
  var targetURL = new URL((event.notification.data && event.notification.data.url) || BASE + "/", self.location.origin).href

  event.waitUntil(clients.matchAll({ type: "window", includeUncontrolled: true }).then(function (clientList) {
    for (var i = 0; i < clientList.length; i++) {
      var client = clientList[i]
      // Another site may share the origin, under its other paths: only
      // Gofer's own pages are navigated.
      var address = client.url && new URL(client.url)
      if (address && address.origin === self.location.origin && address.pathname.indexOf(BASE + "/") === 0) {
        client.navigate(targetURL)
        var framed = client.frameType === "nested"
        return client.focus().then(function () { if (framed) return tellSurroundingPage(targetURL) })
      }
    }
    if (clients.openWindow) return clients.openWindow(targetURL)
  }))
})

// A page of the same origin can show Gofer in a frame and have another part of
// itself in front: it is told that a notification was opened, so it can bring
// the frame forward. The frame has the focus by now, and so has its page.
function tellSurroundingPage(url) {
  return clients.matchAll({ type: "window", includeUncontrolled: true }).then(function (clientList) {
    clientList.forEach(function (client) {
      if (client.frameType === "top-level" && client.focused) client.postMessage({ type: "gofer:notification", url: url })
    })
  })
}
