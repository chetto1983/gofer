const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const basePath = require('./basepath-test-helper.cjs')

// oauth-tab.js: the tab Google's consent ran in tells the other Gofer pages
// where the sign-in ended and closes; each page that hears it goes there.
const source = fs.readFileSync(path.join(__dirname, '../assets/js/oauth-tab.js'), 'utf8')

function element(attributes = {}) {
  const children = []
  return {
    attributes, children, hidden: !!attributes.hidden,
    getAttribute(name) { return Object.prototype.hasOwnProperty.call(attributes, name) ? attributes[name] : null },
    querySelector(selector) { return children.find((child) => selector === '[' + Object.keys(child.attributes)[0] + ']') || null },
    appendChild(child) { children.push(child) },
  }
}

function run({ landing, channels = true, closes = true }) {
  const posted = [], listeners = [], navigations = [], submits = []
  let closed = false
  class BroadcastChannel {
    constructor(name) { this.name = name; listeners.push(this) }
    postMessage(data) { posted.push({ name: this.name, data }) }
    close() {}
  }
  const window = {
    location: { pathname: '/', search: '', hash: '', assign(url) { navigations.push(url) } },
    close() { closed = closes },
  }
  const context = basePath.createContext({
    window,
    document: {
      readyState: 'complete',
      querySelector: (selector) => (selector === '[data-oauth-tab-landing]' ? landing || null : null),
      createElement: () => element(),
      addEventListener(type, handler) { if (type === 'submit') submits.push(handler) },
    },
    setTimeout: (fn) => fn(),
    BroadcastChannel: channels ? BroadcastChannel : undefined,
  })
  context.window.goferNav = { assign: (url) => navigations.push(url) }
  context.goferNav = context.window.goferNav
  vm.runInContext(source, context)
  const submit = (form) => submits.forEach((handler) => handler({ target: form }))
  return { context, posted, listeners, navigations, submit, closed: () => closed }
}

function form(oauthTab) {
  return { elements: oauthTab === undefined ? {} : { oauth_tab: { value: oauthTab } } }
}

const ending = { type: 'accounts-changed', target: '/settings/operations' }

function landingPage(target) {
  const page = element({ 'data-oauth-tab-landing': '', 'data-oauth-tab-return': target })
  page.appendChild(element({ 'data-oauth-tab-closing': '' }))
  page.appendChild(element({ 'data-oauth-tab-fallback': '', hidden: true }))
  return page
}

// The landing posts where the sign-in ended on gofer-accounts, then closes.
{
  const page = landingPage('/settings/operations')
  const tab = run({ landing: page })
  assert.deepEqual(JSON.parse(JSON.stringify(tab.posted)), [{ name: 'gofer-accounts', data: { type: 'accounts-changed', target: '/settings/operations' } }])
  assert.equal(tab.closed(), true)
}

// A tab the browser won't let a script close, or one with no channel, says
// it can be closed instead of staying blank.
for (const options of [{ closes: false }, { channels: false, closes: false }]) {
  const page = landingPage('/settings/accounts')
  const tab = run({ landing: page, ...options })
  assert.equal(page.querySelector('[data-oauth-tab-fallback]').hidden, false, JSON.stringify(options))
  assert.equal(page.querySelector('[data-oauth-tab-closing]').hidden, true, JSON.stringify(options))
  if (options.channels === false) assert.deepEqual(tab.posted, [])
}

// Only the page that started a Google sign-in follows it, so another Gofer
// tab, one mid-compose say, stays where it is.
{
  const other = run({})
  other.submit(form())
  other.submit(form('0'))
  other.listeners[0].onmessage({ data: ending })
  assert.deepEqual(other.navigations, [])
}

// It goes only to a path of Gofer's own.
{
  const frame = run({})
  assert.equal(frame.listeners.length, 1)
  const channel = frame.listeners[0]
  assert.equal(channel.name, 'gofer-accounts')
  frame.submit(form('1'))
  for (const data of [
    { type: 'accounts-changed', target: '//evil.example/x' },
    { type: 'accounts-changed', target: 'https://evil.example/x' },
    { type: 'accounts-changed', target: '/\\evil.example' },
    { type: 'accounts-changed', target: '/settings\\x' },
    { type: 'accounts-changed', target: '/\t/evil.example' },
    { type: 'accounts-changed', target: '/\n/evil.example' },
    { type: 'accounts-changed', target: '/settings\r' },
    { type: 'accounts-changed' },
    { type: 'other', target: '/settings/accounts' },
    null,
  ]) {
    channel.onmessage({ data })
  }
  assert.deepEqual(frame.navigations, [])
  channel.onmessage({ data: ending })
  assert.deepEqual(frame.navigations, ['/settings/operations'])
}

// A page in a browser without BroadcastChannel still loads.
assert.equal(run({ channels: false }).listeners.length, 0)

// openGoogleConsentInTab opens Google's consent in a tab, and leaves other
// providers' forms in the frame.
{
  const page = run({})
  const google = element()
  page.context.window.openGoogleConsentInTab(google, 'gmail')
  assert.equal(google.target, '_blank')
  assert.deepEqual(google.children.map((input) => [input.type, input.name, input.value]), [['hidden', 'oauth_tab', '1']])
  const outlook = element()
  page.context.window.openGoogleConsentInTab(outlook, 'outlook')
  assert.equal(outlook.target, undefined)
  assert.equal(outlook.children.length, 0)
  // The mail error card prepares its form as it renders: only the person
  // submitting it makes the page follow.
  page.listeners[0].onmessage({ data: ending })
  assert.deepEqual(page.navigations, [])
}
{
  const page = run({})
  page.context.window.openGoogleConsentInTab(element(), 'outlook')
  page.listeners[0].onmessage({ data: ending })
  assert.deepEqual(page.navigations, [])
}
console.log('OAuth tab checks passed')
