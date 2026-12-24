const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/sw.js'), 'utf8')
const origin = 'https://cockpit.example.com'

// worker runs sw.js registered with scope, and records what it loads,
// shows, navigates and tells. A window is an address or a client's own fields.
function worker(scope, windows) {
  const seen = { imported: [], rendered: [], navigated: [], opened: [], told: [] }
  const handlers = {}
  vm.runInNewContext(source, {
    URL,
    importScripts: (url) => seen.imported.push(url),
    clients: {
      matchAll: () => Promise.resolve(windows.map((page) => (typeof page === 'string' ? { url: page } : page)).map((page) => ({
        frameType: 'top-level', focused: false, ...page,
        navigate: (target) => seen.navigated.push([page.url, target]), focus: () => Promise.resolve(),
        postMessage: (message) => seen.told.push([page.url, { ...message }]),
      }))),
      openWindow: (target) => { seen.opened.push(target); return Promise.resolve() },
    },
    self: {
      location: new URL(scope + 'sw.js'),
      skipWaiting: () => Promise.resolve(),
      GoferNotificationAvatar: { render: (icon) => { seen.rendered.push(icon); return Promise.resolve(icon) } },
      addEventListener: (name, handler) => { handlers[name] = handler },
      registration: { scope, showNotification: (title, options) => { seen.shown = options; return Promise.resolve() } },
    },
  })
  return { seen, handlers }
}

async function push(sw, data) {
  let pending
  sw.handlers.push({ data: { json: () => data }, waitUntil: (promise) => { pending = promise } })
  await pending
  return sw.seen.shown
}

async function click(sw, url) {
  let pending
  sw.handlers.notificationclick({ notification: { close() {}, data: { url } }, waitUntil: (promise) => { pending = promise } })
  await pending
}

;(async function () {
  const root = worker(origin + '/', [origin + '/folder/inbox'])
  assert.deepEqual(root.seen.imported, ['/assets/js/notification-avatar.js'])
  const shownAtRoot = await push(root, { title: 'Lunch on Friday?', url: '/folder/inbox/42', icon: '/api/avatars/abc' })
  assert.equal(shownAtRoot.data.url, '/folder/inbox/42')
  assert.equal(shownAtRoot.badge, '/assets/logo.png')
  assert.deepEqual(root.seen.rendered, ['/api/avatars/abc'])

  // Registered under a base path, the worker loads, shows and opens
  // Gofer's own addresses under it, and never navigates another page of the
  // origin it shares.
  const app = worker(origin + '/MailClient/', [origin + '/chat', origin + '/MailClient/folder/inbox'])
  assert.deepEqual(app.seen.imported, ['/MailClient/assets/js/notification-avatar.js'])
  const shown = await push(app, { title: 'Lunch on Friday?', url: '/folder/inbox/42', icon: '/api/avatars/abc' })
  assert.equal(shown.data.url, '/MailClient/folder/inbox/42')
  assert.equal(shown.badge, '/MailClient/assets/logo.png')
  assert.deepEqual(app.seen.rendered, ['/MailClient/api/avatars/abc'])
  await push(app, { title: 'No address' })
  assert.equal(app.seen.shown.data.url, '/MailClient/')
  assert.equal(app.seen.rendered[1], '/MailClient/assets/logo.png')
  await push(app, { title: 'Remote picture', icon: 'https://images.example.net/a.png' })
  assert.equal(app.seen.rendered[2], 'https://images.example.net/a.png')

  await click(app, '/MailClient/folder/inbox/42')
  assert.deepEqual(app.seen.navigated, [[origin + '/MailClient/folder/inbox', origin + '/MailClient/folder/inbox/42']])

  assert.deepEqual(app.seen.told, [], 'a Gofer tab has no page around it')

  // A page that frames Gofer is told, and the other windows of the origin are not.
  const framed = worker(origin + '/MailClient/', [
    { url: origin + '/chat', focused: true }, origin + '/c/other',
    { url: origin + '/MailClient/folder/inbox', frameType: 'nested', focused: true },
  ])
  await click(framed, '/MailClient/folder/work')
  assert.deepEqual(framed.seen.navigated, [[origin + '/MailClient/folder/inbox', origin + '/MailClient/folder/work']])
  assert.deepEqual(framed.seen.told, [[origin + '/chat', { type: 'gofer:notification', url: origin + '/MailClient/folder/work' }]])

  const alone = worker(origin + '/MailClient/', [origin + '/chat'])
  await click(alone, undefined)
  assert.deepEqual(alone.seen.navigated, [], 'the other page sharing the origin is left alone')
  assert.deepEqual(alone.seen.opened, [origin + '/MailClient/'])
  console.log('Service worker: root and base-path scopes load, show and open Gofer\'s addresses only.')
})().catch((error) => { console.error(error); process.exit(1) })
