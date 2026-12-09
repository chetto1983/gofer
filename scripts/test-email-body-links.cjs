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
console.log('Message body links: own files under the root and a base path go to Gofer\'s page; others open as links.')
