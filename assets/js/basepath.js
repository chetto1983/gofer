// basepath.js runs first in every Gofer page. Gofer's scripts are written for
// the root. When GOFER_BASE_URL has a path, such as /MailClient, the server
// names it in <meta name="gofer-base-path"> and this file puts it on the
// requests and navigations those scripts make, so they reach Gofer and never
// another part of the site Gofer shares its origin with.
//
// goferURL puts the path on a root path ("/x") once: a URL already under the
// path is left as it is, so the path must not be the first segment of any
// Gofer route. Any other URL of this origin outside the path, written in full
// or relative, is refused with an error: Gofer's scripts address their own
// routes by root path. URLs of other sites and schemes pass untouched.
//
// goferNav, goferPath and goferCookiePath are defined at the root too, where
// they change nothing: Gofer's scripts navigate with goferNav, read the
// current route with goferPath() and set cookies on goferCookiePath, and
// scripts/basepath_guard.sh keeps it that way.
(function () {
  var meta = document.querySelector('meta[name="gofer-base-path"]')
  var base = meta ? meta.getAttribute("content") || "" : ""

  function inBase(path) {
    return path === base || path.indexOf(base + "/") === 0
  }

  function rootPath(text) {
    return text.charAt(0) === "/" && text.charAt(1) !== "/" && text.charAt(1) !== "\\"
  }

  function goferURL(value) {
    if (!base || value == null) return value
    var text = String(value)
    var resolved
    try { resolved = new URL(text, document.baseURI) } catch (_) { return value }
    if (resolved.origin !== location.origin || !/^https?:$/.test(resolved.protocol) || inBase(resolved.pathname)) return value
    if (!rootPath(text)) throw new Error("Gofer refused " + text + ": it is outside " + base + "/")
    return base + resolved.pathname + resolved.search + resolved.hash
  }

  // goferPath is a path of this origin as Gofer's routes know it, without
  // the base path; by default the current page's.
  function goferPath(path) {
    if (path === undefined) path = location.pathname
    return base && inBase(path) ? path.slice(base.length) || "/" : path
  }

  window.goferURL = goferURL
  window.goferPath = goferPath
  window.goferNav = {
    set href(value) { location.href = goferURL(value) },
    assign: function (value) { location.assign(goferURL(value)) },
    replace: function (value) { location.replace(goferURL(value)) },
  }
  // The server moves its own cookies from Path=/ to the base path, so a
  // script's cookie must name the same path: a cookie is known by its name
  // and path, and the server could not clear or replace one set at the root,
  // which would also ride every request of the site Gofer shares its origin
  // with.
  window.goferCookiePath = base || "/"
  if (!base) return

  var nativeFetch = window.fetch
  window.fetch = function (input, init) {
    try {
      if (input instanceof Request) {
        var rewritten = goferURL(input.url)
        if (rewritten !== input.url) input = new Request(rewritten, input)
      } else {
        input = goferURL(input)
      }
    } catch (error) {
      return Promise.reject(new TypeError(error.message))
    }
    return nativeFetch.call(this, input, init)
  }

  var nativeOpen = XMLHttpRequest.prototype.open
  XMLHttpRequest.prototype.open = function (method, url) {
    var args = Array.prototype.slice.call(arguments)
    args[1] = goferURL(url)
    return nativeOpen.apply(this, args)
  }

  var NativeEventSource = window.EventSource
  if (NativeEventSource) {
    var GoferEventSource = function (url, config) { return new NativeEventSource(goferURL(url), config) }
    GoferEventSource.prototype = NativeEventSource.prototype
    GoferEventSource.CONNECTING = NativeEventSource.CONNECTING
    GoferEventSource.OPEN = NativeEventSource.OPEN
    GoferEventSource.CLOSED = NativeEventSource.CLOSED
    window.EventSource = GoferEventSource
  }

  // A page notification loads its pictures from the page's origin, but the
  // browser takes them from the options, which no setter above sees.
  var NativeNotification = window.Notification
  if (NativeNotification) {
    var GoferNotification = function (title, options) {
      var own = {}
      for (var key in options || {}) own[key] = options[key]
      ;["icon", "badge", "image"].forEach(function (name) {
        if (own[name] == null) return
        try { own[name] = goferURL(own[name]) } catch (_) { delete own[name] }
      })
      return new NativeNotification(title, own)
    }
    GoferNotification.prototype = NativeNotification.prototype
    Object.defineProperty(GoferNotification, "permission", { get: function () { return NativeNotification.permission } })
    GoferNotification.requestPermission = function () { return NativeNotification.requestPermission.apply(NativeNotification, arguments) }
    window.Notification = GoferNotification
  }

  ;["pushState", "replaceState"].forEach(function (name) {
    var native = history[name]
    history[name] = function (state, title, url) {
      return url == null ? native.call(this, state, title) : native.call(this, state, title, goferURL(url))
    }
  })

  var nativeWindowOpen = window.open
  window.open = function (url) {
    var args = Array.prototype.slice.call(arguments)
    if (args.length) args[0] = goferURL(url)
    return nativeWindowOpen.apply(this, args)
  }

  if (navigator.sendBeacon) {
    var nativeBeacon = navigator.sendBeacon.bind(navigator)
    navigator.sendBeacon = function (url, data) {
      try { url = goferURL(url) } catch (_) { return false }
      return nativeBeacon(url, data)
    }
  }

  if (navigator.serviceWorker) {
    var container = navigator.serviceWorker
    var nativeRegister = container.register.bind(container)
    container.register = function (url, options) {
      try { url = goferURL(url) } catch (error) { return Promise.reject(error) }
      return nativeRegister(url, options)
    }
    var nativeGet = container.getRegistration.bind(container)
    container.getRegistration = function (url) {
      if (url == null) return nativeGet()
      try { url = goferURL(url) } catch (error) { return Promise.reject(error) }
      return nativeGet(url)
    }
  }

  // The URL properties scripts set on frames, images, links and forms.
  ;[
    [window.HTMLIFrameElement, "src"], [window.HTMLImageElement, "src"], [window.HTMLScriptElement, "src"],
    [window.HTMLSourceElement, "src"], [window.HTMLMediaElement, "src"], [window.HTMLEmbedElement, "src"],
    [window.HTMLAnchorElement, "href"], [window.HTMLLinkElement, "href"], [window.HTMLFormElement, "action"],
  ].forEach(function (pair) {
    if (!pair[0]) return
    var proto = pair[0].prototype
    var descriptor = Object.getOwnPropertyDescriptor(proto, pair[1])
    if (!descriptor || !descriptor.set) return
    Object.defineProperty(proto, pair[1], {
      configurable: true, enumerable: descriptor.enumerable, get: descriptor.get,
      set: function (value) { descriptor.set.call(this, goferURL(value)) },
    })
  })
  var urlAttributes = { src: 1, href: 1, action: 1, formaction: 1, poster: 1 }
  var nativeSetAttribute = Element.prototype.setAttribute
  Element.prototype.setAttribute = function (name, value) {
    if (urlAttributes[String(name).toLowerCase()] === 1 && typeof value === "string") value = goferURL(value)
    return nativeSetAttribute.call(this, name, value)
  }

  // Links and forms whose address was written without the setters above,
  // such as in markup a script built, get the path when they are used.
  function fixElement(event) {
    var el = event.target && event.target.closest && event.target.closest("a[href], form[action]")
    if (!el) return
    var attr = el.tagName === "FORM" ? "action" : "href"
    var value = el.getAttribute(attr)
    try {
      var fixed = goferURL(value)
    } catch (_) {
      event.preventDefault()
      return
    }
    if (fixed !== value) el.setAttribute(attr, fixed)
  }
  document.addEventListener("click", fixElement, true)
  document.addEventListener("auxclick", fixElement, true)
  document.addEventListener("submit", fixElement, true)
})()
