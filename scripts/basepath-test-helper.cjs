// Runs assets/js/basepath.js for a test's vm context, as every Gofer page
// runs it first, so code that navigates with goferNav and reads the route
// with goferPath() can run. The page is at the root: no base path. The test
// may keep its location in context.location or context.window.location, and
// may replace it while it runs. createContext and runInNewContext are vm's,
// with basepath.js loaded.
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const source = fs.readFileSync(path.join(__dirname, '../assets/js/basepath.js'), 'utf8')

function loadBasePath(context) {
  const current = () => (context.window && context.window.location) || context.location
  const location = new Proxy({}, {
    get(_, name) {
      const value = current()[name]
      return typeof value === 'function' ? value.bind(current()) : value
    },
    set(_, name, value) {
      current()[name] = value
      return true
    },
  })
  const window = {}
  vm.runInContext(source, vm.createContext({ window, location, document: { querySelector: () => null } }))
  for (const name of ['goferURL', 'goferPath', 'goferNav']) {
    context[name] = window[name]
    if (context.window) context.window[name] = window[name]
  }
  return context
}

module.exports = {
  createContext: (context) => vm.createContext(loadBasePath(context)),
  runInNewContext: (code, context) => vm.runInNewContext(code, loadBasePath(context)),
}
