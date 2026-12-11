const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/basepath.js'), 'utf8')
const origin = 'https://cockpit.example.com'

// page runs basepath.js in a page at address, told base, with recording
// stand-ins for the browser's URL sinks.
function page(base, address) {
  const calls = []
  const location = { href: origin + address, origin, pathname: address }
  location.assign = (value) => calls.push(['assign', value])
  location.replace = (value) => calls.push(['replace', value])
  const proto = (attr) => {
    const p = {}
    Object.defineProperty(p, attr, {
      configurable: true, enumerable: true,
      get() { return this['_' + attr] },
      set(value) { this['_' + attr] = String(value) },
    })
    return p
  }
  function Element() {}
  Element.prototype.setAttribute = function (name, value) { this[name] = value }
  const listeners = {}
  const window = {
    fetch(input) { calls.push(['fetch', input instanceof Request ? input.url : input]); return Promise.resolve('sent') },
    open(url) { calls.push(['open', url]) },
    EventSource: function (url) { calls.push(['EventSource', url]) },
    Notification: Object.assign(function (title, options) { calls.push(['Notification', title, { ...options }]) }, { permission: 'granted', requestPermission: () => Promise.resolve('granted') }),
    HTMLImageElement: { prototype: proto('src') },
    HTMLAnchorElement: { prototype: proto('href') },
    HTMLFormElement: { prototype: proto('action') },
  }
  window.EventSource.CONNECTING = 0
  window.EventSource.OPEN = 1
  window.EventSource.CLOSED = 2
  function XMLHttpRequest() {}
  XMLHttpRequest.prototype.open = function (method, url) { calls.push(['xhr', method, url]) }
  const history = {
    pushState(state, title, url) { calls.push(['pushState', url]) },
    replaceState(state, title, url) { calls.push(['replaceState', url]) },
  }
  const document = {
    baseURI: origin + address,
    querySelector(selector) {
      assert.equal(selector, 'meta[name="gofer-base-path"]')
      return base === null ? null : { getAttribute: () => base }
    },
    addEventListener(name, callback) { listeners[name] = callback },
  }
  window.window = window
  window.location = location
  window.document = document
  window.history = history
  window.navigator = {}
  window.XMLHttpRequest = XMLHttpRequest
  window.Element = Element
  window.URL = URL
  window.Request = Request
  window.Promise = Promise
  window.Error = Error
  window.TypeError = TypeError
  vm.runInNewContext(source, window)
  return { window, calls, listeners, location, Element, XMLHttpRequest }
}

// At the root, the helpers exist and change nothing, and no sink is wrapped.
for (const base of [null, '']) {
  const root = page(base, '/folder/inbox')
  assert.equal(typeof root.window.goferNav, 'object')
  assert.equal(root.window.goferPath(), '/folder/inbox')
  assert.equal(root.window.goferURL('/settings'), '/settings')
  assert.equal(root.window.goferURL(origin + '/api/x'), origin + '/api/x')
  root.window.goferNav.assign('/login')
  assert.deepEqual(root.calls.pop(), ['assign', '/login'])
  root.window.fetch('/api/x')
  assert.deepEqual(root.calls.pop(), ['fetch', '/api/x'])
  assert.equal(root.window.goferCookiePath, '/')
}

const app = page('/MailClient', '/MailClient/folder/inbox')
const { goferURL, goferPath, goferNav } = app.window

// Scripts set their cookies on the path the server moves its own to, so the
// server can clear the language pick a page set.
assert.equal(app.window.goferCookiePath, '/MailClient')
{
  const cookies = []
  const listeners = {}
  const window = { goferCookiePath: app.window.goferCookiePath, location: { reload() {} } }
  window.document = {
    addEventListener(name, callback) { listeners[name] = callback },
    set cookie(value) { cookies.push(value) },
  }
  window.window = window
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, '../assets/js/public-language.js'), 'utf8'), window)
  listeners.change({ target: { value: 'it', closest: () => ({}) } })
  assert.equal(cookies.length, 2)
  for (const cookie of cookies) assert.match(cookie, /; path=\/MailClient;/, cookie)
}

// Root paths get the path once; URLs under it are left alone.
assert.equal(goferURL('/settings'), '/MailClient/settings')
assert.equal(goferURL('/folder/inbox?page=2#top'), '/MailClient/folder/inbox?page=2#top')
assert.equal(goferURL('/MailClient/settings'), '/MailClient/settings')
assert.equal(goferURL('/MailClient'), '/MailClient')
assert.equal(goferURL('/MailClient/MailClient/x'), '/MailClient/MailClient/x', 'a doubled path is not prefixed again')
assert.equal(goferURL('/MailClientX'), '/MailClient/MailClientX', 'a longer first segment is outside the path')
assert.equal(goferURL('/MailClient/../api/me'), '/MailClient/api/me', 'dot segments cannot lead a root path out')
assert.equal(goferURL('settings?tab=1'), 'settings?tab=1', 'a relative URL that stays inside is left alone')
assert.equal(goferURL(origin + '/MailClient/email/1/body'), origin + '/MailClient/email/1/body')
const inside = new URL(origin + '/MailClient/x')
assert.equal(goferURL(inside), inside)

// Other sites and schemes pass untouched.
for (const other of ['https://accounts.google.com/o/oauth2/auth', '//cdn.example.net/a.js', 'mailto:alex@example.com',
  'data:image/png;base64,AA', 'blob:' + origin + '/0f1e', 'javascript:void(0)', '#reply', '']) {
  assert.equal(goferURL(other), other, other)
}
assert.equal(goferURL(null), null)

// Any other URL of this origin outside the path is refused.
for (const outside of [origin + '/api/identity', '//cockpit.example.com/api/identity', '../../api/identity',
  'https://cockpit.example.com/MailClient/../api', new URL(origin + '/api/identity')]) {
  assert.throws(() => goferURL(outside), /outside \/MailClient\//, String(outside))
}

assert.equal(goferPath(), '/folder/inbox')
assert.equal(goferPath('/MailClient'), '/')
assert.equal(goferPath('/MailClient/settings'), '/settings')
assert.equal(goferPath('/settings'), '/settings')
assert.equal(goferPath('/MailClientX/a'), '/MailClientX/a')

// Every wrapped sink sends root paths under the path and refuses escapes.
goferNav.href = '/login'
assert.equal(app.location.href, '/MailClient/login')
goferNav.assign('/settings')
goferNav.replace('/folder/sent')
assert.deepEqual(app.calls.splice(0), [['assign', '/MailClient/settings'], ['replace', '/MailClient/folder/sent']])

app.window.fetch('/api/events')
app.window.fetch(new Request(origin + '/MailClient/api/x'))
new app.XMLHttpRequest().open('POST', '/api/messages/1/read')
new app.window.EventSource('/api/events')
app.window.history.pushState(null, '', '/folder/archive')
app.window.history.replaceState({}, '')
app.window.open('/email/1/body?print=1', '_blank')
assert.deepEqual(app.calls.splice(0), [
  ['fetch', '/MailClient/api/events'],
  ['fetch', origin + '/MailClient/api/x'],
  ['xhr', 'POST', '/MailClient/api/messages/1/read'],
  ['EventSource', '/MailClient/api/events'],
  ['pushState', '/MailClient/folder/archive'],
  ['replaceState', undefined],
  ['open', '/MailClient/email/1/body?print=1'],
])
assert.equal(app.window.EventSource.OPEN, 1)

// A page notification's pictures come from under the path; one outside it
// is left out rather than loaded.
new app.window.Notification('New mail', { body: 'Lunch on Friday?', icon: '/assets/logo.png', badge: origin + '/api/identity', tag: 't' })
assert.deepEqual(app.calls.splice(0), [['Notification', 'New mail', { body: 'Lunch on Friday?', icon: '/MailClient/assets/logo.png', tag: 't' }]])
new app.window.Notification('New mail', { icon: 'data:image/png;base64,AA' })
assert.deepEqual(app.calls.splice(0), [['Notification', 'New mail', { icon: 'data:image/png;base64,AA' }]])
assert.equal(app.window.Notification.permission, 'granted')

const refused = app.window.fetch(origin + '/api/identity')
assert.equal(app.calls.length, 0, 'a refused fetch is never sent')
refused.then(() => assert.fail('a refused fetch resolved'), (error) => assert.match(error.message, /outside/))
assert.throws(() => new app.XMLHttpRequest().open('GET', origin + '/api/identity'), /outside/)
assert.throws(() => app.window.history.pushState(null, '', '//cockpit.example.com/'), /outside/)

const image = Object.create(app.window.HTMLImageElement.prototype)
image.src = '/api/avatars/abc'
assert.equal(image.src, '/MailClient/api/avatars/abc')
assert.throws(() => { image.src = origin + '/api/avatars/abc' }, /outside/)
const link = new app.Element()
link.setAttribute('href', '/settings')
link.setAttribute('class', '/not-a-url')
assert.equal(link.href, '/MailClient/settings')
assert.equal(link.class, '/not-a-url')

// A closed admin dialog gives the page behind it its own address back, under
// the path, and leaves alone an address the bar already shows.
{
  const admin = page('/MailClient', '/MailClient/admin/groups')
  admin.location.search = '?tab=settings'
  let address = '/admin/groups?tab=settings'
  const listeners = {}
  const main = { getAttribute: () => address, removeAttribute() {} }
  admin.window.addEventListener = () => {}
  admin.window.document = {
    baseURI: admin.location.href,
    readyState: 'loading',
    addEventListener(name, callback) { (listeners[name] ||= []).push(callback) },
    querySelector: (selector) => (selector === '[data-admin-dialog-return]' ? main : null),
    getElementById: () => null,
  }
  vm.runInContext(fs.readFileSync(path.join(__dirname, '../assets/js/admin.js'), 'utf8'), admin.window)
  const close = () => listeners.close.forEach((callback) => callback({ target: { tagName: 'DIALOG' } }))
  close()
  assert.deepEqual(admin.calls.splice(0), [], 'the address the bar shows is not set again')
  address = '/admin/groups'
  close()
  assert.deepEqual(admin.calls.splice(0), [['replaceState', '/MailClient/admin/groups']])
}

// A link written without the setters gets the path when it is followed, and
// one that leads out of it is not followed at all.
function click(href) {
  const anchor = new app.Element()
  anchor.tagName = 'A'
  anchor.getAttribute = () => href
  const event = { target: { closest: () => anchor }, defaultPrevented: false, preventDefault() { this.defaultPrevented = true } }
  app.listeners.click(event)
  return { href: anchor.href, prevented: event.defaultPrevented }
}
assert.deepEqual(click('/folder/inbox'), { href: '/MailClient/folder/inbox', prevented: false })
assert.deepEqual(click('/MailClient/folder/inbox'), { href: undefined, prevented: false })
assert.deepEqual(click(origin + '/api/identity'), { href: undefined, prevented: true })

console.log('basepath.js: root no-ops, idempotent prefixing, refused escapes, and every wrapped sink passed.')
