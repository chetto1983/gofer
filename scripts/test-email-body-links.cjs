// Links in a message open in a new tab, image map areas included: one opened
// in the message's frame would show the page it leads to inside Gofer. A
// link to one of the message's own files, under the root or a base path, is
// handed to Gofer's page to download instead.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

// The message body document's link script is written in Go
// (emailExternalLinksScript in internal/handler/handler.go).
const goSource = fs.readFileSync(path.join(__dirname, '../internal/handler/handler.go'), 'utf8')
const match = /func emailExternalLinksScript\(\) \[\]byte \{\n\treturn \[\]byte\(`<script>([\s\S]*?)<\/script>`\)/.exec(goSource)
assert(match, 'emailExternalLinksScript not found')

// clickLink runs the script in a body document at address and clicks a link
// to href, reporting whether it was handed to Gofer's page to download.
function clickLink(address, href) {
  const origin = 'https://cockpit.example.com'
  const posted = []
  let onClick
  const link = {
    href: new URL(href, origin + address).href,
    getAttribute: () => href,
    setAttribute() {},
    relList: { add() {} },
  }
  vm.runInNewContext(match[1], {
    URL,
    location: new URL(origin + address),
    parent: { postMessage: (message) => posted.push(message) },
    document: {
      querySelectorAll: () => [],
      addEventListener: (name, callback) => { onClick = callback },
    },
  })
  const event = { target: { closest: () => link }, preventDefault() {} }
  onClick(event)
  return posted.length === 1 && posted[0].type === 'emailOpenFile'
}

assert.equal(clickLink('/email/7/body', '/api/message-file/inline/7/logo?sig=a'), true)
assert.equal(clickLink('/MailClient/email/7/body', '/MailClient/api/message-file/inline/7/logo?sig=a'), true,
  'under a base path, the message\'s own files are still downloaded by Gofer\'s page')
assert.equal(clickLink('/MailClient/email/7/body/translated', '/MailClient/api/message-file/remote/7/a.png'), true)
assert.equal(clickLink('/MailClient/email/7/body', '/api/message-file/inline/7/logo'), false, 'a file outside the base path is not Gofer\'s')
assert.equal(clickLink('/email/7/body', 'https://example.com/api/message-file/inline/7/logo'), false)
assert.equal(clickLink('/email/7/body', '/other/api/message-file/inline/7/logo'), false)

// Elements that know their tag, attributes and parent: enough for the
// selectors the script uses, a tag with [href].
function element(tag, attrs, parent) {
  const el = {
    tagName: tag, attrs: { ...attrs }, parent,
    getAttribute: name => name in el.attrs ? el.attrs[name] : null,
    setAttribute: (name, value) => { el.attrs[name] = String(value) },
    relList: { add: (...values) => { el.attrs.rel = [el.attrs.rel, ...values].filter(Boolean).join(' ') } },
    matches: selector => selector.split(',').some(part => {
      const m = part.trim().match(/^(\w+)\[href\]$/)
      assert.ok(m, `unexpected selector ${part}`)
      return m[1] === tag && 'href' in el.attrs
    }),
    closest: selector => {
      for (let node = el; node; node = node.parent) if (node.matches(selector)) return node
      return null
    },
  }
  Object.defineProperty(el, 'href', { get: () => el.attrs.href })
  return el
}

const map = element('map', {})
const area = element('area', { href: 'https://example.com/menu' }, map)
const link = element('a', { href: 'https://example.com/' })
const later = element('area', { href: 'https://example.com/later' }, map)
const all = [map, area, link]
let click = null
const context = vm.createContext({
  URL, location: new URL('https://gofer.example/email/7/body'), parent: { postMessage() {} },
  document: {
    querySelectorAll: selector => ({ forEach: fn => all.filter(el => el.matches(selector)).forEach(fn) }),
    addEventListener: (type, fn) => { if (type === 'click') click = fn },
  },
})
vm.runInContext(match[1], context)

for (const [name, el] of [['link', link], ['area', area]]) {
  assert.equal(el.attrs.target, '_blank', name)
  assert.match(el.attrs.rel, /noopener/, name)
}
// One added after the message loaded is fixed when clicked.
click({ target: later, preventDefault() {} })
assert.equal(later.attrs.target, '_blank')
assert.match(later.attrs.rel, /noopener/)

console.log('Message body links: links and image map areas open in a new tab; own files under the root and a base path go to Gofer\'s page.')
