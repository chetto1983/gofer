const assert = require('node:assert/strict')
const { spawnSync } = require('node:child_process')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')

const guard = path.join(__dirname, 'basepath_guard.sh')

// run checks a folder holding files (name to content) and returns the exit
// status and each rule's count.
function run(files) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'basepath-guard-'))
  try {
    for (const [name, content] of Object.entries(files)) fs.writeFileSync(path.join(dir, name), content)
    const result = spawnSync('bash', [guard], { env: { ...process.env, BASEPATH_GUARD_DIR: dir }, encoding: 'utf8' })
    const counts = {}
    for (const line of result.stdout.split('\n')) {
      const match = /^([a-z-]+)\s+(\d+)$/.exec(line)
      if (match) counts[match[1]] = Number(match[2])
    }
    return { status: result.status, counts, stdout: result.stdout }
  } finally {
    fs.rmSync(dir, { recursive: true, force: true })
  }
}

// A folder with nothing to check fails: a guard that read no file proves nothing.
const empty = run({})
assert.notEqual(empty.status, 0, empty.stdout)
assert.match(empty.stdout, /nothing was checked/)

const clean = run({ 'ok.js': 'goferNav.href = "/settings"\nvar location = goferPath()\ndocument.cookie = "a=1; path=" + window.goferCookiePath\n' +
  'document.querySelectorAll(\'a[hx-get^="/folder/"], [data-href="/x"], img[src^="data:"], [data-contact-backfill-form] button\')\n' })
assert.equal(clean.status, 0, clean.stdout)

for (const [line, rule] of [
  ['location = "/settings"', 'nav-location'],
  ['self.location = "/settings"', 'nav-location'],
  ['top.location = "/settings"', 'nav-location'],
  ['parent.location = "/settings"', 'nav-location'],
  ['self.location.href = "/settings"', 'nav-assign'],
  ['top.location.replace("/settings")', 'nav-call'],
  ['document.cookie = "gofer_lang=it; path=/; max-age=60"', 'cookie-path'],
  ['document.cookie = `sidebar=true; Path=/; max-age=60`', 'cookie-path'],
  ['document.querySelector(\'form[action="/admin/contacts/backfill"] button\')', 'url-selector'],
  ['document.querySelectorAll("a[href^=\'/folder/\']")', 'url-selector'],
  ['el.matches("img[src = \\"/assets/logo.png\\"]")', 'url-selector'],
]) {
  const hit = run({ 'bad.js': line + '\n' })
  assert.notEqual(hit.status, 0, line)
  assert.equal(hit.counts[rule], 1, line + '\n' + hit.stdout)
}

console.log('basepath_guard.sh: empty input fails, clean input passes, and each navigation and cookie rule fires.')
