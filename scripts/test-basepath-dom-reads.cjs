// Under a base path, the server writes the path on the addresses of the
// pages it renders, and basepath.js writes it on the ones scripts set. A
// script that reads such an address back from the page must judge it as one
// of Gofer's own, and must still refuse any address that would reach the
// rest of the site from outside the path.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const read = (name) => fs.readFileSync(path.join(__dirname, '../assets/js', name), 'utf8')
const app = read('app.js')
const slice = (start, end) => {
  const from = app.indexOf(start)
  assert.ok(from >= 0, `${start} is missing`)
  const to = app.indexOf(end, from)
  assert.ok(to > from, `${end} is missing`)
  return app.slice(from, to)
}
const origin = 'https://cockpit.example.com'

// page runs basepath.js, told base, then code, in a page with just the DOM
// the code touches: one element at a time, parsed from and written back to
// markup as innerHTML does.
function page(base, code, extra) {
  const address = (base || '') + '/folder/inbox'
  function Element() {}
  const setRaw = (el, name, value) => {
    const found = el._attrs.find((a) => a.name === name)
    if (found) found.value = String(value)
    else el._attrs.push({ name, value: String(value) })
  }
  Element.prototype.getAttribute = function (name) {
    const found = this._attrs.find((a) => a.name === name)
    return found ? found.value : null
  }
  Element.prototype.setAttribute = function (name, value) { setRaw(this, name, value) }
  Element.prototype.hasAttribute = function (name) { return this._attrs.some((a) => a.name === name) }
  Element.prototype.removeAttribute = function (name) {
    const i = this._attrs.findIndex((a) => a.name === name)
    if (i >= 0) this._attrs.splice(i, 1)
  }
  Element.prototype.remove = function () { this.removed = true }
  Object.defineProperty(Element.prototype, 'attributes', { get() { return this._attrs } })
  const htmlElement = (tag, urlAttribute) => {
    function Tag() {}
    Tag.prototype = Object.create(Element.prototype)
    for (const name of [urlAttribute, 'alt']) {
      Object.defineProperty(Tag.prototype, name, {
        configurable: true, enumerable: true,
        get() { return this.getAttribute(name) || '' },
        set(value) { setRaw(this, name, value) },
      })
    }
    return Tag
  }
  const HTMLImageElement = htmlElement('IMG', 'src')
  const HTMLAnchorElement = htmlElement('A', 'href')
  const kebab = (key) => 'data-' + key.replace(/[A-Z]/g, (c) => '-' + c.toLowerCase())
  const create = (tag) => {
    const el = Object.create((tag === 'A' ? HTMLAnchorElement : HTMLImageElement).prototype)
    el.tagName = tag
    el._attrs = []
    el.dataset = new Proxy({}, {
      get: (_, key) => el.getAttribute(kebab(key)) ?? undefined,
      set: (_, key, value) => { setRaw(el, kebab(key), value); return true },
    })
    return el
  }
  const parse = (markup) => {
    const tag = /^<img\b([^>]*)>$/.exec(markup.trim())
    if (!tag) return null
    const img = create('IMG')
    for (const m of tag[1].matchAll(/([\w-]+)(?:="([^"]*)")?/g)) img._attrs.push({ name: m[1], value: m[2] || '' })
    return img
  }
  const template = () => {
    let img = null
    const content = {
      querySelectorAll(selector) {
        if (!img || img.removed) return []
        if (selector === 'img') return [img]
        if (selector === 'img[src]') return img.hasAttribute('src') ? [img] : []
        if (selector === 'img[data-compose-inline-image]') return img.hasAttribute('data-compose-inline-image') ? [img] : []
        return []
      },
    }
    return {
      content,
      set innerHTML(markup) { img = parse(markup) },
      get innerHTML() {
        if (!img || img.removed) return ''
        return '<img' + img._attrs.map((a) => ' ' + a.name + '="' + a.value + '"').join('') + '>'
      },
      get img() { return img },
    }
  }
  let current = null
  const clicks = []
  const window = {
    location: { href: origin + address, origin, pathname: address },
    document: {
      baseURI: origin + address,
      querySelector: (selector) => (selector === 'meta[name="gofer-base-path"]' && base ? { getAttribute: () => base } : null),
      addEventListener() {},
      createElement: (tag) => {
        if (tag !== 'a') return (current = template())
        const link = create('A')
        link.click = () => clicks.push(link.getAttribute('href'))
        return link
      },
      createTreeWalker: () => {
        const img = current.img
        let done = !img || img.removed
        return { currentNode: img, nextNode: () => (done ? false : (done = true)) }
      },
      body: { appendChild() {} },
    },
    history: { pushState() {}, replaceState() {} },
    navigator: {},
    XMLHttpRequest: function () {},
    HTMLImageElement,
    HTMLAnchorElement,
    Element,
    NodeFilter: { SHOW_ELEMENT: 1 },
    URL,
    Proxy,
    goferT: (key) => key,
    clicks,
    ...extra,
  }
  window.XMLHttpRequest.prototype.open = function () {}
  window.window = window
  vm.createContext(window)
  vm.runInContext(read('basepath.js'), window)
  vm.runInContext(code, window)
  return window
}

// A reply, a forward or a reopened draft keeps the quoted message's inline
// images. The editor names each one by its preview address, which
// basepath.js writes under the path.
{
  const code = [
    slice('var _composeImageRoutes =', 'function _composeEditorText('),
    slice('function _composeHTMLForEditor(', 'function syncComposeEditor('),
    slice('function _composeHoldRemoteContent(', 'function syncComposeRemoteImagesNotice('),
  ].join('\n')
  const stubs = { _inlineComposeStyleRules() {}, composeSourceRemoteAllowed: () => true, _composePlainToHTML: (text) => text }
  const compose = (base) => page(base, code, stubs)
  const logo = { id: 7, content_id: 'logo@example.com', filename: 'logo.png', content_type: 'image/png', size: 10, existing: true, preview_url: '/api/attachments/7/preview' }
  const quoted = '<img src="cid:logo@example.com" alt="Logo">'
  const srcOf = (markup) => (/\ssrc="([^"]*)"/.exec(markup) || [])[1]

  for (const base of ['', '/MailClient']) {
    const window = compose(base)
    // A reply or a forward quotes the message through composeSourceBodyHTML;
    // the editor then takes the quote, as a reopened draft's body, through
    // _composeHTMLForEditor and the cleaner again.
    const quote = window.composeSourceBodyHTML({ html_body: quoted, inline_images: [logo] })
    const editor = window._sanitizeComposeHTML(window._composeHTMLForEditor(quote, [logo]))
    assert.equal(srcOf(quote), base + '/api/attachments/7/preview', `the quote keeps its image under "${base}"`)
    assert.equal(srcOf(editor), base + '/api/attachments/7/preview', `the editor keeps the quoted image under "${base}"`)
    assert.match(editor, /data-compose-inline-quoted=""/)
    const draft = window._sanitizeComposeHTML(window._composeHTMLForEditor(quoted, [logo]))
    assert.equal(srcOf(draft), base + '/api/attachments/7/preview', `a reopened draft keeps its image under "${base}"`)
  }

  // Any image of Gofer's own routes is written under the path; nothing that
  // would load from outside it is kept.
  const clean = (src) => srcOf(compose('/MailClient')._sanitizeComposeHTML('<img src="' + src + '">'))
  assert.equal(clean('/MailClient/api/inline-content/1/2'), '/MailClient/api/inline-content/1/2')
  assert.equal(clean('/MailClient/compose/attachments/a1/preview'), '/MailClient/compose/attachments/a1/preview')
  assert.equal(clean('/api/attachments/7/preview'), '/MailClient/api/attachments/7/preview', 'a root path goes under the path')
  assert.equal(clean('/api/remote-assets/9'), '/MailClient/api/remote-assets/9')
  assert.equal(clean(origin + '/MailClient/api/attachments/7/preview'), origin + '/MailClient/api/attachments/7/preview')
  assert.equal(clean('https://cdn.example.net/logo.png'), 'https://cdn.example.net/logo.png')
  assert.equal(clean('cid:logo@example.com'), 'cid:logo@example.com')
  for (const outside of [origin + '/api/attachments/7/preview', '//cockpit.example.com/api/attachments/7/preview', '//evil.example.net/api/attachments/7',
    '/MailClient', '/MailClientX/api/attachments/7/preview', '/mailclient/api/attachments/7/preview', '/MailClient/../api/attachments/7/preview',
    '/MailClient/%2e%2e/api/attachments/7/preview', '/api/conversations', 'javascript:alert(1)']) {
    assert.equal(clean(outside), undefined, outside)
  }

  // Dot segments cannot lead from an image route to another of Gofer's
  // routes, under the path or at the root: the browser would load the
  // resolved one, with the person's cookies.
  for (const base of ['', '/MailClient']) {
    const cleanAt = (src) => srcOf(compose(base)._sanitizeComposeHTML('<img src="' + src + '">'))
    for (const dotted of [base + '/api/attachments/../../../api/conversations', base + '/api/attachments/%2e%2e/%2e%2e/%2e%2e/api/conversations',
      base + '/api/attachments/.%2E/.%2e/api/conversations', base + '/api/inline-content/1/../../../api/conversations',
      origin + base + '/api/attachments/../../api/conversations', origin + '/api/conversations', 'javascript:alert(1)']) {
      assert.equal(cleanAt(dotted), undefined, `"${base}": ${dotted}`)
    }
    assert.equal(cleanAt(base + '/api/attachments/7/preview'), base + '/api/attachments/7/preview', `"${base}"`)
    assert.equal(cleanAt(origin + base + '/api/attachments/7/preview'), origin + base + '/api/attachments/7/preview', `"${base}"`)
    assert.equal(cleanAt('/MailClientX/api/attachments/7/preview'), undefined, `"${base}"`)
  }

  // A remote image the message names only by data-remote-src is held to the
  // same rule, and one on this origin outside the path does not stop the
  // rest of the message from being cleaned.
  const remote = (src) => srcOf(compose('/MailClient')._sanitizeComposeHTML('<img data-remote-src="' + src + '">'))
  assert.equal(remote('https://cdn.example.net/logo.png'), 'https://cdn.example.net/logo.png')
  assert.equal(remote(origin + '/api/conversations'), undefined)
}

// A signature's own images are data: addresses, which the Markdown tab reads
// each file as: a path of Gofer's attachments belongs to a message, never to
// a signature, and is dropped like any other address of this origin that
// would load from outside the path.
{
  const settings = read('settings.js')
  const from = settings.indexOf('function sanitizeSignatureStyle(')
  const code = settings.slice(from, settings.indexOf('function setSignatureModeButtonState(', from)) +
    '\nfunction DOMParser() {}\n' +
    'DOMParser.prototype.parseFromString = function (markup) {\n' +
    '  var t = document.createElement("template"); t.innerHTML = markup\n' +
    '  return { body: { querySelectorAll: function (s) { return t.content.querySelectorAll(s) }, get innerHTML() { return t.innerHTML } }, createTreeWalker: document.createTreeWalker }\n' +
    '}\n'
  const srcOf = (markup) => (/\ssrc="([^"]*)"/.exec(markup) || [])[1]
  const png = 'data:image/png;base64,iVBORw0KGgo='
  for (const base of ['', '/MailClient']) {
    const sign = (img) => srcOf(page(base, code).sanitizeSignatureHTML(img))
    assert.equal(sign('<img src="' + png + '">'), png, `a data: image stays under "${base}"`)
    assert.equal(sign('<img src="cid:logo@example.com">'), 'cid:logo@example.com')
    assert.equal(sign('<img src="https://cdn.example.net/logo.png">'), 'https://cdn.example.net/logo.png')
    assert.equal(sign('<img data-remote-src="https://cdn.example.net/logo.png">'), 'https://cdn.example.net/logo.png')
    for (const route of ['/api/attachments/7/preview', '/api/inline-content/1/2', '/compose/attachments/a1/preview']) {
      for (const src of [route, base + route]) assert.equal(sign('<img src="' + src + '">'), undefined, `"${base}": ${src}`)
    }
    assert.equal(sign('<img src="javascript:alert(1)">'), undefined)
  }
  const sign = (img) => srcOf(page('/MailClient', code).sanitizeSignatureHTML(img))
  for (const outside of [origin + '/api/conversations', origin + '/MailClient/../api/conversations']) {
    assert.equal(sign('<img src="' + outside + '">'), undefined, outside)
    assert.equal(sign('<img data-remote-src="' + outside + '">'), undefined, outside)
  }
}

// A message frame asks the page to save one of the message's own files; the
// page saves only a file of that message under the path.
{
  const code = slice('function downloadEmailFile(', 'window.addEventListener("message"')
  for (const base of ['', '/MailClient']) {
    const window = page(base, code)
    window.downloadEmailFile('42', base + '/api/message-file/inline/42/report.pdf')
    window.downloadEmailFile('42', origin + base + '/api/message-file/remote/42/photo.png')
    assert.deepEqual(window.clicks.splice(0), [origin + base + '/api/message-file/inline/42/report.pdf', origin + base + '/api/message-file/remote/42/photo.png'], `"${base}"`)
    window.downloadEmailFile('41', base + '/api/message-file/inline/42/report.pdf')
    assert.deepEqual(window.clicks, [], 'another message\'s file is not saved')
  }
  const window = page('/MailClient', code)
  for (const outside of ['/api/message-file/inline/42/report.pdf', origin + '/api/message-file/inline/42/report.pdf',
    '/MailClientX/api/message-file/inline/42/report.pdf', '/mailclient/api/message-file/inline/42/report.pdf',
    '/MailClient/../api/message-file/inline/42/report.pdf', '/MailClient/%2e%2e/api/message-file/inline/42/report.pdf',
    '//evil.example.net/MailClient/api/message-file/inline/42/report.pdf', '/MailClient', 'javascript:alert(1)']) {
    assert.doesNotThrow(() => window.downloadEmailFile('42', outside), outside)
    assert.deepEqual(window.clicks, [], outside)
  }
}

// A contact's picture that changed is set again on the avatars showing it,
// and only on those: the address the page shows is under the path, the
// one the event names is at the root.
{
  const from = app.indexOf('function applyAvatarURLToNode(')
  const code = app.slice(from, app.indexOf('\n  }\n', from)) + '\n}'
  for (const base of ['', '/MailClient']) {
    const window = page(base, code, { hideContactAvatarFallback() {} })
    const img = Object.create(window.HTMLImageElement.prototype)
    img._attrs = []
    img.setAttribute('src', '/api/avatars/alex')
    const sets = []
    const setAttribute = img.setAttribute
    img.setAttribute = function (name, value) { sets.push(value); return setAttribute.call(this, name, value) }
    const node = { querySelector: () => img }
    window.applyAvatarURLToNode(node, '/api/avatars/alex')
    assert.deepEqual(sets, [], `the same picture is not set again under "${base}"`)
    window.applyAvatarURLToNode(node, '/api/avatars/alex?v=2')
    assert.equal(img.getAttribute('src'), base + '/api/avatars/alex?v=2')
  }
}

console.log('basepath DOM reads ok')
