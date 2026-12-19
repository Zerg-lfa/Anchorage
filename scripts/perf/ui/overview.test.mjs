import test from 'node:test'
import { readFile } from 'node:fs/promises'
import assert from 'node:assert/strict'
import { fileURLToPath } from 'node:url'
import { setTimeout as delay } from 'node:timers/promises'
import { launchLocal } from './run.mjs'

const origin = 'http://127.0.0.1:38764'
const card = '#app .card[href="#/projects/demo"]'
const packages = state => '#app [data-overview-packages="' + state + '"]'

function serverCards(data) {
  const escape = value => value.replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;')
  const groups = [...data.groups.map(g => g.id), undefined]
  const blocks = groups.map(id => {
    const links = data.projects.filter(p => p.kind !== 'packages' && p.group_id === id).map(p =>
      `<a class="card" href="#/projects/${encodeURIComponent(p.name)}"><div class="card-title"><span class="name">${escape(p.name)}</span><span class="badge"></span></div><p class="desc">${escape(p.description || '')}</p><div class="stats">0</div></a>`)
    return links.length ? `<div class="group-block"><div class="grid">${links.join('')}</div></div>` : ''
  })
  return `<div class="early-overview" data-rendered><section><div class="section-head"></div>${blocks.join('')}</section></div>`
}

async function open(t, respond, hash = '#/', beforeAsset, init, indexHeaders, embedded) {
  const browser = await launchLocal(origin)
  t.after(() => browser.close())
  const context = await browser.newContext()
  const page = await context.newPage()
  if (init) await page.addInitScript(init)
  const errors = []
  page.on('pageerror', e => errors.push(e.message))
  t.after(() => assert.deepEqual(errors, []))
  page.setDefaultTimeout(3000)
  await page.route('**/*', async route => {
    const url = new URL(route.request().url())
    if (url.origin !== origin) return route.abort()
    const path = url.pathname
    if (path === '/' || /^\/ui\/static\/[\w.-]+$/.test(path)) {
      const file = path === '/' ? 'index.html' : path.split('/').pop()
      if (beforeAsset) await beforeAsset(file, page)
      if (path === '/' && embedded !== undefined) {
        const html = await readFile(new URL('../../../internal/ui/static/index.html', import.meta.url), 'utf8')
        const data = embedded ? `<script type="application/json" id="session-data">${JSON.stringify(embedded).replaceAll('<', '\\u003c')}</script>` : ''
        return route.fulfill({contentType: 'text/html', body: html.replace('<html ', '<html data-bootstrap ').replace('<p class="loading">Загрузка…</p>', embedded ? serverCards(embedded) : '').replace('</body>', data + '</body>')})
      }
      return route.fulfill({headers: path === '/' ? indexHeaders : undefined, path: fileURLToPath(new URL('../../../internal/ui/static/' + file, import.meta.url))})
    }
    const result = await respond(path, route.request())
    const project = {name: 'demo', artifact_count: 1}
    const json = {'/api/v1/me': {name: 'tester', kind: 'user'}, '/api/v1/systeminfo': {},
      '/api/v1/projects': [project], '/api/v1/projects/demo': project}
    await route.fulfill(result ?? {json: json[path] ?? []})
  })
  await page.goto(origin + '/' + hash, {waitUntil: 'domcontentloaded'})
  return page
}

for (const path of ['/ui/docs', '/api/v1/ecosystems']) {
  test('project opens while waiting for ' + path, async t => {
    let release, started, requests = 0
    const gate = new Promise(resolve => { release = resolve })
    const pending = new Promise(resolve => { started = resolve })
    const page = await open(t, async p => {
      if (p === path) { requests++; started(); await gate }
      if (p === '/api/v1/ecosystems') return {json: [{id: 'go', packages: 73, versions: 100, vulnerable: 0}]}
    })
    try {
      await Promise.race([pending, delay(3000).then(() => { throw Error('missing ' + path) })])
      await delay(500)
      assert.ok(await page.locator(card).isVisible())
      if (path.endsWith('ecosystems')) assert.ok(await page.locator(packages('loading')).isVisible())
      await page.locator(card).click()
      await page.waitForURL('**/#/projects/demo**')
      await page.locator(card).waitFor({state: 'detached'})
      await page.locator('#app .tabs a[href="#/projects/demo/members"]').waitFor()
    } finally { release() }
    await page.waitForLoadState('networkidle')
    assert.equal(await page.locator('[data-overview-packages]').count(), 0)
    assert.match(page.url(), /#\/projects\/demo/)
    assert.equal(requests, 1)
    assert.equal(await page.locator('#sb-nav a[href="#/packages/go"] .count').textContent(), '73')
  })
}

test('failed summary can be retried without replacing the project', async t => {
  let calls = 0
  const page = await open(t, p => {
    if (p === '/ui/docs') return {status: 500, json: {}}
    if (p === '/api/v1/ecosystems') return ++calls === 1 ? {status: 500, json: {}} : {json: []}
  })
  const retry = page.locator(packages('error') + ' button')
  await retry.waitFor()
  const link = await page.locator(card).elementHandle()
  await link.focus()
  assert.equal(calls, 1)
  await retry.evaluate(button => button.click())
  await page.locator(packages('empty')).waitFor({state: 'attached'})
  assert.equal(calls, 2)
  assert.ok(await link.evaluate(el => el.isConnected && document.activeElement === el))
})

test('late package summary cannot replace another session’s counts', async t => {
  let user = 'alpha', release
  const gate = new Promise(resolve => { release = resolve })
  const page = await open(t, async p => {
    if (p === '/api/v1/me') return {json: {name: user, kind: 'user'}}
    if (p === '/api/v1/projects') return {json: [{name: user}]}
    if (p === '/api/v1/ecosystems') {
      const count = user === 'alpha' ? 12345 : 67890
      if (count === 12345) await gate
      return {json: [{id: 'go', packages: count, versions: count, vulnerable: 0}]}
    }
  })
  try {
    await page.locator('#app .card[href="#/projects/alpha"]').waitFor()
    user = 'beta'
    await page.evaluate(() => window.dispatchEvent(new StorageEvent('storage',
      {key: 'anchorage.authEpoch', storageArea: localStorage, newValue: 'beta'})))
    await page.locator('#app .card[href="#/projects/beta"]').waitFor()
    await page.locator(packages('ready')).waitFor()
  } finally { release() }
  await page.waitForLoadState('networkidle')
  assert.match(await page.locator('#app .fmt-go .eco-v').innerText(), /^67890/)
  assert.doesNotMatch(await page.locator('body').innerText(), /12345|alpha/)
})

test('direct search waits for session but not sidebar or docs', async t => {
  let allowSession, allowMenu
  const session = new Promise(resolve => { allowSession = resolve })
  const menu = new Promise(resolve => { allowMenu = resolve })
  const seen = new Set()
  const page = await open(t, async path => {
    seen.add(path)
    if (path === '/api/v1/systeminfo') await session
    if (path === '/api/v1/projects' || path === '/ui/docs') await menu
    if (path === '/api/v1/search') return {json: {items: [], total: 0}}
  }, '#/search?q=pkg')
  try {
    for (let i = 0; i < 100 && !seen.has('/api/v1/me'); i++) await delay(20)
    assert.ok(seen.has('/api/v1/me'))
    assert.ok(!seen.has('/api/v1/search'))
    allowSession()
    await page.locator('#app [aria-live="polite"]').getByText(/Nothing found|Ничего не найдено/).waitFor({timeout: 3000})
    assert.ok(seen.has('/api/v1/projects') && seen.has('/ui/docs'))
  } finally { allowSession(); allowMenu() }
  await page.locator('#sb-nav a[href="#/projects/demo"]').first().waitFor({timeout: 3000})
})

test('restricted search never starts before login', async t => {
  const calls = []
  const page = await open(t, path => {
    if (!path.startsWith('/ui/static/')) calls.push(path)
    if (path === '/api/v1/systeminfo') return {json: {anonymous_browse: false, limited: true}}
    if (path === '/api/v1/me') return {status: 401, json: {}}
  }, '#/search?q=pkg')
  await page.waitForURL('**/#/login**', {timeout: 3000})
  assert.deepEqual(calls.sort(), ['/api/v1/me', '/api/v1/systeminfo'])
})

test('hover warms search and return refreshes non-interactive rows', async t => {
  let calls = 0, release
  const gate = new Promise(resolve => { release = resolve })
  const page = await open(t, async path => {
    if (path !== '/api/v1/search') return
    const n = ++calls
    if (n === 3) await gate
    return {json: {items: [{id: n, project: 'demo', format: 'pypi', name: 'result-' + (n === 3 ? 2 : 1), version: '1.0'}], total: 1}}
  })
  await page.locator(card).waitFor()
  const link = page.locator('#sb-nav a[href="#/search"]').first()
  const ready = page.waitForResponse(r => r.url().includes('/api/v1/search'))
  await link.hover()
  await (await ready).finished()
  await link.click()
  await page.locator('#app tbody').getByText('result-1').first().waitFor()
  await page.waitForFunction(() => !inflightGets.size)
  assert.equal(calls, 2)
  await page.evaluate(() => { location.hash = '#/' })
  await page.locator(card).waitFor()
  try {
    await page.evaluate(() => { location.hash = '#/search' })
    await page.locator('#app [inert] tbody').getByText('result-1').first().waitFor()
  } finally { release() }
  await page.locator('#app tbody').getByText('result-2').first().waitFor()
  assert.equal(await page.locator('#app [inert]').count(), 0)
  assert.equal(calls, 3)
})

test('page snapshots are bounded and invalidated by session, writes and access denial', async t => {
  const page = await open(t, path => {
    if (path === '/api/v1/search') return {json: {items: [], total: 0}}
    if (path === '/api/v1/denied') return {status: 403, json: {}}
    if (path === '/api/v1/change') return {json: {}}
  })
  await page.locator(card).waitFor()
  const sizes = await page.evaluate(async () => {
    const load = q => readPage('/api/v1/search?q=' + q, () => {})
    const size = () => state.pages?.size ?? 0
    for (let i = 0; i < 6; i++) await load(i)
    const result = [size(), state.pages.has('/api/v1/search?q=0')]
    nextSession()
    result.push(size())
    await load(7)
    await api('POST', '/api/v1/change', {})
    result.push(size())
    await load(8)
    await api('GET', '/api/v1/denied').catch(() => {})
    result.push(size())
    const pending = load(9)
    nextSession()
    await pending.catch(() => {})
    result.push(size())
    return result
  })
  assert.deepEqual(sizes, [4, false, 0, 0, 0, 0])
})

test('failed catalog prefetch falls back to a normal navigation', async t => {
  let calls = 0
  const page = await open(t, path => {
    if (path === '/api/v1/ecosystems/python/packages') {
      return ++calls === 1 ? {status: 503, json: {}} : {json: {items: [], total: 0}}
    }
  })
  await page.locator(card).waitFor()
  const link = page.locator('#sb-nav a[href="#/packages/python"]').first()
  const response = page.waitForResponse(r => r.url().includes('/python/packages'))
  await link.focus()
  await (await response).finished()
  await link.press('Enter')
  await page.waitForLoadState('networkidle')
  await page.waitForFunction(() => location.hash.startsWith('#/packages/python') && !inflightGets.size)
  assert.equal(calls, 2)
})

test('denial removes the prefetched search preview', async t => {
  let calls = 0, release
  const gate = new Promise(resolve => { release = resolve })
  const page = await open(t, async path => {
    if (path !== '/api/v1/search') return
    if (++calls === 1) return {json: {items: [{id: 1, name: 'cached-row', version: '1', format: 'pypi', project: 'demo'}], total: 1}}
    await gate
    return {status: 403, json: {}}
  })
  await page.locator(card).waitFor()
  const link = page.locator('#sb-nav a[href="#/search"]').first()
  await link.focus()
  await page.waitForFunction(() => state.pages?.has('/api/v1/search?'))
  try {
    await link.press('Enter')
    await page.locator('#app [inert] tbody').getByText('cached-row').first().waitFor()
  } finally { release() }
  await page.waitForFunction(() => !state.pages && !document.querySelector('#app [inert]'))
  assert.doesNotMatch(await page.locator('#app').innerText(), /cached-row/)
})

test('overview reuses the same card only after matching project data arrives', async t => {
  let calls = 0, release
  const gate = new Promise(resolve => { release = resolve })
  const page = await open(t, async path => {
    if (path === '/api/v1/projects' && ++calls === 2) await gate
    if (path === '/api/v1/search') return {json: {items: [], total: 0}}
  })
  await page.locator(card).waitFor()
  await page.evaluate(() => { location.hash = '#/search' })
  await page.locator('#app input[type="search"]').waitFor()
  await page.evaluate(() => { location.hash = '#/' })
  let preview
  try {
    await page.locator('#app [inert] .card').first().waitFor()
    preview = await page.locator(card).elementHandle()
  } finally { release() }
  await page.locator('#app #ov-svc').waitFor()
  assert.ok(await preview.evaluate(node => node.isConnected && !node.closest('[inert]')))
  assert.equal(calls, 2)
})

test('package request overlaps project access check and hidden project clears cache', async t => {
  let release, requests = 0
  const gate = new Promise(resolve => { release = resolve })
  const page = await open(t, async path => {
    if (path === '/api/v1/projects/demo') {
      await gate
      return {status: 404, json: {}}
    }
    if (path === '/api/v1/projects/demo/artifacts') {
      requests++
      return {json: {items: [{id: 1, name: 'restricted-package', format: 'pypi'}], total: 1}}
    }
  })
  await page.locator(card).waitFor()
  await page.evaluate(() => { location.hash = '#/projects/demo/packages' })
  try {
    await page.waitForFunction(() => performance.getEntriesByType('resource').some(r => r.name.includes('/demo/artifacts?')))
    assert.doesNotMatch(await page.locator('#app').innerText(), /restricted-package/)
  } finally { release() }
  await page.waitForFunction(() => !state.pages && !inflightGets.size)
  assert.doesNotMatch(await page.locator('#app').innerText(), /restricted-package/)
  assert.equal(requests, 1)
})

test('stale project permissions are ignored while the next session is loading', async t => {
  let release
  const gate = new Promise(resolve => { release = resolve })
  const page = await open(t, async path => {
    if (path === '/api/v1/projects/demo') {
      await gate
      return {json: {name: 'demo', allowed_actions: ['manage']}}
    }
  })
  await page.locator(card).waitFor()
  await page.evaluate(() => { location.hash = '#/projects/demo/settings' })
  try {
    await page.waitForFunction(() => inflightGets.has('/api/v1/projects/demo'))
    await page.evaluate(() => nextSession())
  } finally { release() }
  await page.waitForLoadState('networkidle')
  assert.equal(await page.locator('#app .tabs').count(), 0)
})

test('matching search confirmation reuses the table and enables actions', async t => {
  let calls = 0, release
  const gate = new Promise(resolve => { release = resolve })
  const page = await open(t, async path => {
    if (path !== '/api/v1/search') return
    if (++calls === 2) await gate
    return {json: {items: [{id: 1, project: 'demo', name: 'cached', version: '1', format: 'pypi'}], total: 1}}
  })
  await page.locator(card).waitFor()
  const link = page.locator('#sb-nav a[href="#/search"]').first()
  await link.focus()
  await page.waitForFunction(() => state.pages?.has('/api/v1/search?'))
  let table
  try {
    await link.press('Enter')
    const preview = page.locator('#app [inert] table')
    await preview.waitFor()
    table = await preview.elementHandle()
    await table.evaluate(el => {
      const preview = el.closest('[inert]')
      window.previewRemoved = false
      const observer = new MutationObserver(records => {
        if (records.some(record => Array.from(record.removedNodes).some(node => node === preview || node.contains(el)))) {
          window.previewRemoved = true
        }
      })
      observer.observe(preview.parentNode, {childList: true, subtree: true})
    })
  } finally { release() }
  await page.waitForFunction(() => !document.querySelector('#app [inert]') && !inflightGets.size)
  assert.ok(await table.evaluate(el => el.isConnected && !window.previewRemoved))
  const expander = page.locator('#app .expander').first()
  assert.equal(await page.locator('#app tr.detail').count(), 0)
  await expander.click()
  assert.equal(await expander.getAttribute('aria-expanded'), 'true')
  const target = await expander.getAttribute('aria-controls')
  assert.equal(await page.locator('#app tr.detail').getAttribute('id'), target)
  await expander.click()
  assert.equal(await expander.getAttribute('aria-expanded'), 'false')
  await expander.click()
  assert.equal(await page.locator('#app tr.detail').count(), 1)
})

test('sidebar shows the active project beyond the limit and preserves expansion', async t => {
  const projects = Array.from({length: 12}, (_, i) => ({name: 'demo-' + i}))
  const page = await open(t, path => {
    if (path === '/api/v1/projects') return {json: projects}
    if (path === '/api/v1/projects/demo-9') return {json: projects[9]}
  })
  const links = page.locator('#sb-nav a[href^="#/projects/demo-"]')
  await page.locator('#app .card[href="#/projects/demo-9"]').waitFor()
  assert.equal(await links.count(), 5)
  await page.locator('#app .card[href="#/projects/demo-9"]').click()
  await page.locator('#sb-nav a[href="#/projects/demo-9"]').waitFor()
  assert.equal(await links.count(), 6)
  await page.locator('#sb-nav .sb-more').first().click()
  assert.equal(await links.count(), 12)
  await page.locator('#sb-filter').fill('demo-10')
  assert.equal(await links.count(), 1)
})

test('date formatting follows the active language and keeps invalid values', async t => {
  const page = await open(t, () => {})
  await page.locator(card).waitFor()
  const dates = await page.evaluate(() => {
    const input = '2025-01-02T03:04:05Z'
    const result = []
    for (const lang of ['en', 'ru', 'en']) {
      setLang(lang)
      result.push([fmtDate(input), new Date(input).toLocaleString(uiLocale())])
    }
    result.push([fmtDate('bad'), 'bad'], [fmtDate(null), '—'])
    return result
  })
  for (const [actual, expected] of dates) assert.equal(actual, expected)
})

test('search sorting and expansion survive deferred detail creation', async t => {
  const page = await open(t, path => {
    if (path === '/api/v1/search') return {json: {
      items: ['pkg-10', 'pkg-2'].map((name, id) => ({id: id + 1, project: 'demo', format: 'pypi', name, version: '1'})),
      total: 2,
    }}
  }, '#/search')
  const rows = page.locator('#app tbody tr:not(.detail)')
  await rows.first().waitFor()
  await rows.first().locator('.expander').click()
  assert.equal(await page.locator('#app tr.detail').count(), 1)
  await page.locator('#app th[data-key="name"] button').click()
  assert.equal(await page.locator('#app tr.detail').count(), 0)
  assert.equal(await rows.first().locator('.expander').getAttribute('data-name'), 'pkg-2')
  await rows.last().locator('.expander').click()
  assert.equal(await rows.last().locator('.expander').getAttribute('aria-controls'), await page.locator('#app tr.detail').getAttribute('id'))
})

test('offscreen project cards remain reachable by keyboard', async t => {
  const page = await open(t, path => {
    if (path === '/api/v1/projects') return {json: Array.from({length: 100}, (_, i) => ({name: 'demo-' + i}))}
  })
  const cards = page.locator('#app .grid > .card')
  await cards.nth(99).waitFor({state: 'attached'})
  await cards.nth(98).focus()
  await page.keyboard.press('Tab')
  await page.waitForFunction(() => {
    const last = document.querySelectorAll('#app .grid > .card')[99]
    return last === document.activeElement && last.getBoundingClientRect().top < innerHeight && last.firstElementChild.checkVisibility({contentVisibilityAuto: true})
  })
})

test('long search tables keep columns aligned and the last result interactive', async t => {
  const page = await open(t, path => {
    if (path === '/api/v1/search') return {json: {
      items: Array.from({length: 100}, (_, id) => ({id: id + 1, project: 'demo', format: 'pypi', name: 'pkg-' + (100 - id), version: '1'})),
      total: 100,
    }}
  }, '#/search')
  const rows = page.locator('#app tbody tr:not(.detail)')
  await rows.nth(99).waitFor({state: 'attached'})
  assert.equal(await page.getByRole('table').count(), 1)
  assert.equal(await page.getByRole('row').count(), 101)
  await page.locator('#app th[data-key="name"] button').click()
  const last = rows.last()
  assert.equal(await last.evaluate(row => getComputedStyle(row).contentVisibility), 'auto')
  const toggle = last.locator('.expander')
  assert.equal(await toggle.getAttribute('data-name'), 'pkg-100')
  await toggle.focus()
  await page.waitForFunction(() => document.activeElement?.dataset.name === 'pkg-100' && document.activeElement.checkVisibility({contentVisibilityAuto: true}))
  assert.ok(await last.evaluate(row => {
    const headers = row.closest('table').tHead.rows[0].cells
    const wrap = row.closest('.table-wrap').getBoundingClientRect()
    return row.lastChild.getBoundingClientRect().right <= wrap.right + 1 &&
      Array.from(row.cells).every((cell, i) => cell.offsetWidth === headers[i].offsetWidth)
  }))
  await toggle.press('Enter')
  await page.locator('#app tr.detail').waitFor()
  assert.equal(await toggle.getAttribute('aria-expanded'), 'true')
  await page.setViewportSize({width: 390, height: 800})
  assert.equal(await last.evaluate(row => getComputedStyle(row).display), 'table-row')
  await toggle.click()
  assert.equal(await toggle.getAttribute('aria-expanded'), 'false')
})

test('idle snapshots expire independently of later refreshes', async t => {
  const page = await open(t, path => {
    if (path === '/api/v1/search') return {json: {items: [], total: 0}}
  })
  await page.locator(card).waitFor()
  await page.clock.install()
  await page.evaluate(async () => {
    nextSession()
    clearTimeout(pageExpiryTimer)
    pageExpiryTimer = undefined
    await readPage('/api/v1/search?q=first')
  })
  await page.clock.fastForward(3000)
  await page.evaluate(() => readPage('/api/v1/search?q=second'))
  await page.clock.fastForward(2500)
  assert.deepEqual(await page.evaluate(() => [...state.pages.keys()]), ['/api/v1/search?q=second'])
  await page.clock.fastForward(3000)
  assert.equal(await page.evaluate(() => state.pages.size), 0)
})

test('fresh early results skip the snapshot and delayed ones keep it inert', async t => {
  const page = await open(t, () => {})
  await page.locator(card).waitFor()
  const result = await page.evaluate(async () => {
    const path = projectPackagesPath('demo')
    const pages = state.pages ??= new Map()
    const value = {items: [{name: 'pkg'}]}
    pages.set(path, {json: JSON.stringify(value), expires: performance.now() + 5000})
    let calls = 0
    const preview = () => {
      calls++
      const row = document.createElement('div')
      document.body.append(row)
      return row
    }
    await readPage(path, preview, null, {path, pages, result: Promise.resolve(value)})
    const initial = calls
    let finish
    const pending = new Promise(resolve => { finish = resolve })
    const response = readPage(path, preview, null, {path, pages, result: pending})
    await new Promise(requestAnimationFrame)
    const locked = state.pagePreview?.inert
    finish(value)
    await response
    return [initial, calls, locked, state.pagePreview]
  })
  assert.deepEqual(result, [0, 1, true, null])
})

test('delegated actions respect permissions and select the sorted artifact', async t => {
  const requests = []
  const page = await open(t, path => {
    if (path === '/api/v1/me') return {json: {name: 'tester', kind: 'user', global_actions: ['scan']}}
    if (path === '/api/v1/search') return {json: {
      items: ['z', 'a'].map((name, i) => ({id: i + 1, project: 'demo', name, version: '1', format: 'pypi', scan: {status: 'success', summary: {HIGH: 1}}})),
      total: 2,
    }}
    if (path.endsWith('/scan')) {
      requests.push(path)
      return {json: {}}
    }
  }, '#/search')
  await page.locator('#app th[data-key="name"] button').click()
  const first = page.locator('#app tbody tr').first()
  await first.locator('[data-action="delete"]').evaluate(btn => btn.click())
  assert.equal(await page.locator('dialog[open]').count(), 0)
  await first.locator('.cve').first().click()
  assert.equal(await first.locator('.expander').getAttribute('aria-expanded'), 'true')
  const scanned = page.waitForResponse(r => r.url().endsWith('/scan'))
  await first.locator('[data-action="scan"]').click()
  await scanned
  assert.deepEqual(requests, ['/api/v1/artifacts/2/scan'])
})

test('delegated deletion still requires confirmation and ignores nested detail controls', async t => {
  const page = await open(t, path => {
    if (path === '/api/v1/me') return {json: {name: 'tester', kind: 'user', is_admin: true}}
    if (path === '/api/v1/search') return {json: {items: [{id: 42, name: 'demo-archive', version: '2', format: 'pypi', project: 'demo'}], total: 1}}
  }, '#/search')
  const methods = []
  page.on('request', r => methods.push(r.method()))
  await page.locator('#app .expander').click()
  await page.locator('#app tr.detail td').first().evaluate(cell => {
    const button = document.createElement('button')
    button.dataset.action = 'delete'
    cell.append(button)
    button.click()
  })
  assert.equal(await page.locator('dialog[open]').count(), 0)
  await page.locator('#app td.actions [data-action="delete"]').click()
  const dialog = page.locator('dialog[open]')
  await dialog.waitFor()
  assert.match(await dialog.innerText(), /demo-archive 2/)
  await page.keyboard.press('Escape')
  await dialog.waitFor({state: 'detached'})
  assert.ok(!methods.includes('DELETE'))
})

test('overview skips admin scripts and settings load once on demand', async t => {
  const page = await open(t, path => {
    if (path === '/api/v1/me') return {json: {name: 'tester', kind: 'user', is_admin: true}}
    if (path === '/api/v1/admin/settings') return {json: {}}
  })
  await page.locator(card).waitFor()
  const scripts = () => page.evaluate(() => performance.getEntriesByType('resource').filter(r => /admin-(settings|access|storage)\.js/.test(r.name)).length)
  assert.equal(await scripts(), 0)
  await page.locator('#sb-nav a[href="#/admin/settings"]').click()
  await page.waitForFunction(() => performance.getEntriesByType('resource').some(r => r.name.endsWith('/api/v1/admin/settings')))
  assert.equal(await scripts(), 1)
  await page.evaluate(() => Promise.all([loadAdminScript('admin-settings'), loadAdminScript('admin-settings')]))
  assert.equal(await scripts(), 1)
  assert.equal(await page.evaluate(() => PROJECT_SETTINGS_SECTIONS.filter(s => s.key === 'limits').length), 1)
})

test('direct access to user groups registers detail routes before dispatch', async t => {
  const page = await open(t, path => {
    if (path === '/api/v1/me') return {json: {name: 'tester', kind: 'user', is_admin: true}}
    if (path === '/api/v1/roles') return {json: {project_roles: [], system_roles: []}}
  }, '#/admin/user-groups')
  await page.waitForFunction(() => performance.getEntriesByType('resource').some(r => r.name.endsWith('/api/v1/user-groups')))
  assert.ok(await page.evaluate(() => routes.some(r => r.re.test('/admin/users/42'))))
})

test('failed storage script can be retried without a page reload', async t => {
  const page = await open(t, path => {
    if (path === '/api/v1/me') return {json: {name: 'tester', kind: 'user', is_admin: true}}
  })
  await page.locator(card).waitFor()
  await page.route('**/admin-storage.js', route => route.abort(), {times: 1})
  await page.evaluate(() => { location.hash = '#/admin/storage' })
  await page.locator('#app button.primary').click()
  await page.waitForFunction(() => performance.getEntriesByType('resource').some(r => r.name.endsWith('/api/v1/admin/storage')))
  assert.equal(await page.evaluate(() => ADMIN_PAGES.filter(p => p.key === 'storage').length), 1)
})

test('refreshing audit rows does not register resize handlers per table', async t => {
  const page = await open(t, () => {})
  await page.locator(card).waitFor()
  const handlers = await page.evaluate(async () => {
    const original = window.addEventListener
    let count = 0
    window.addEventListener = function(type, ...args) {
      if (type === 'resize') count++
      return original.call(this, type, ...args)
    }
    const app = document.getElementById('app')
    for (let i = 0; i < 20; i++) app.replaceChildren(auditTable([{username: 'tester', action: 'pull', resource: 'repo/' + i}]))
    await new Promise(requestAnimationFrame)
    window.addEventListener = original
    return count
  })
  assert.equal(handlers, 0)
  assert.equal(await page.locator('#app .audit-wrap tbody tr').count(), 1)
})

test('cold overview loads projects and groups after session checks while app.js is pending', async t => {
  const calls = []
  let release
  const started = new Promise(resolve => { release = resolve })
  let beforeScriptsReady
  const page = await open(t, path => {
    calls.push(path)
    if (calls.includes('/api/v1/projects') && calls.includes('/api/v1/groups')) release()
  }, '#/', async file => {
    if (file !== 'app.js') return
    await Promise.race([started, delay(1500)])
    beforeScriptsReady = calls.filter(path => path.startsWith('/api/')).sort()
  })
  await page.locator(card).waitFor()
  assert.deepEqual(beforeScriptsReady, ['/api/v1/groups', '/api/v1/me', '/api/v1/projects', '/api/v1/systeminfo'])
  for (const resource of ['me', 'systeminfo', 'projects', 'groups']) {
    assert.equal(calls.filter(path => path === '/api/v1/' + resource).length, 1)
  }
  assert.equal(await page.evaluate(() => typeof openCliSecret), 'undefined')
})

test('cold boot skips cookie prefetch for robot credentials', async t => {
  const calls = []
  const page = await open(t, (path, req) => {
    if (path === '/api/v1/me' || path === '/api/v1/systeminfo') calls.push(req.headers().authorization)
    if (path === '/api/v1/me') return {json: {name: 'demo', kind: 'robot'}}
  }, '#/', null, () => sessionStorage.setItem('anchorage.auth', 'Robot ZGVtbzp0ZXN0'))
  await page.locator(card).waitFor()
  assert.deepEqual(calls, ['Basic ZGVtbzp0ZXN0', 'Basic ZGVtbzp0ZXN0'])
})

test('cold boot discards session and project responses after a cross-tab login', async t => {
  let release
  const started = new Promise(resolve => { release = resolve })
  let users = 0
  let projects = 0
  const page = await open(t, path => {
    if (path === '/api/v1/me') return {json: {kind: 'user', name: ++users === 1 ? 'previous' : 'current'}}
    if (path === '/api/v1/projects' && ++projects === 1) {
      release()
      return {json: [{name: 'private-previous'}]}
    }
  }, '#/', async (file, tab) => {
    if (file !== 'app.js') return
    await Promise.race([started, delay(1500)])
    await tab.evaluate(() => localStorage.setItem('anchorage.authEpoch', 'changed'))
  })
  await page.locator(card).waitFor()
  assert.equal(users, 2)
  assert.equal(projects, 2)
  assert.equal(await page.locator('[href="#/projects/private-previous"]').count(), 0)
  assert.match(await page.locator('#user-menu-btn').innerText(), /current/)
})

test('restricted overview never loads projects for a rejected session', async t => {
  const calls = []
  const page = await open(t, path => {
    if (path.startsWith('/api/')) calls.push(path)
    if (path === '/api/v1/systeminfo') return {json: {anonymous_browse: false, limited: true}}
    if (path === '/api/v1/me') return {status: 401, json: {}}
  })
  await page.waitForURL('**/#/login**')
  assert.deepEqual(calls.sort(), ['/api/v1/me', '/api/v1/systeminfo'])
})

test('overview waits for both session checks and shares one project request', async t => {
  let allow
  const pending = new Promise(resolve => { allow = resolve })
  const paths = []
  const page = await open(t, async path => {
    if (path.startsWith('/api/')) paths.push(path)
    if (path === '/api/v1/systeminfo') await pending
  })
  try {
    await page.waitForFunction(() => initialSession?.requests.size === 0)
    assert.deepEqual(paths.slice().sort(), ['/api/v1/me', '/api/v1/systeminfo'])
  } finally { allow() }
  await page.locator(card).waitFor()
  for (const resource of ['me', 'systeminfo', 'projects', 'groups']) {
    assert.equal(paths.filter(path => path === '/api/v1/' + resource).length, 1)
  }
  assert.equal(await page.evaluate(() => initialSession), null)
})

const cookieHint = {'Server-Timing': 'session-cookie'}
const initialData = name => ({
  me: {name, kind: 'user', session: true}, systeminfo: {}, groups: [],
  projects: [{name: 'demo', artifact_count: 1}]
})

test('cold overview consumes one bootstrap and refreshes on later navigation', async t => {
  const calls = []
  const page = await open(t, path => {
    calls.push(path)
    if (path === '/api/v1/bootstrap') return {json: initialData('tester')}
  }, '#/', null, null, cookieHint)
  await page.locator(card).waitFor()
  const startup = /^\/api\/v1\/(bootstrap|projects|me|groups|systeminfo)$/
  assert.deepEqual(calls.filter(p => startup.test(p)), ['/api/v1/bootstrap'])
  await page.evaluate(() => route())
  assert.equal(calls.filter(p => p === '/api/v1/bootstrap').length, 1)
  assert.equal(calls.filter(p => p === '/api/v1/projects').length, 1)
})

for (const status of [404, 200]) {
  test('old or incomplete bootstrap falls back to one request per resource ' + status, async t => {
    const calls = []
    const page = await open(t, path => {
      calls.push(path)
      if (path === '/api/v1/bootstrap') return {status, json: {me: {name: 'stale', kind: 'user'}}}
    }, '#/', null, null, cookieHint)
    await page.locator(card).waitFor()
    for (const resource of ['bootstrap', 'me', 'systeminfo', 'projects', 'groups']) {
      assert.equal(calls.filter(path => path === '/api/v1/' + resource).length, 1)
    }
    assert.match(await page.locator('#user-menu-btn').innerText(), /tester/)
  })
}

test('cookie bootstrap is discarded after a change of login while scripts load', async t => {
  let release
  const started = new Promise(resolve => { release = resolve })
  const page = await open(t, path => {
    if (path === '/api/v1/bootstrap') {
      release()
      return {json: {...initialData('old'), projects: [{name: 'private-previous'}]}}
    }
  }, '#/', async (file, tab) => {
    if (file !== 'app.js') return
    await Promise.race([started, delay(1500)])
    await tab.evaluate(() => localStorage.setItem('anchorage.authEpoch', 'changed'))
  }, null, cookieHint)
  await page.locator(card).waitFor()
  assert.equal(await page.locator('[href="#/projects/private-previous"]').count(), 0)
  assert.match(await page.locator('#user-menu-btn').innerText(), /tester/)
})

test('expired cookie cannot display speculative project data', async t => {
  const calls = []
  const page = await open(t, path => {
    calls.push(path)
    if (path === '/api/v1/systeminfo') return {json: {anonymous_browse: false, limited: true}}
    if (path === '/api/v1/bootstrap' || path === '/api/v1/me') return {status: 401, json: {}}
  }, '#/', null, null, cookieHint)
  await page.waitForURL('**/#/login*')
  assert.equal(await page.locator(card).count(), 0)
  assert.equal(calls.includes('/api/v1/projects'), false)
})

test('overview counts grouped services and repositories without sorting hidden repositories', async t => {
  const page = await open(t, path => {
    if (path === '/api/v1/groups') return {json: [{id: 1, name: 'team'}]}
    if (path === '/api/v1/projects') return {json: [
      {name: 'demo', group_id: 1, description: '<b>literal</b>'},
      {name: 'alpha'},
      {name: 'pkg-z', kind: 'packages'},
      {name: 'pkg-a', kind: 'packages'},
      {name: 'pkg-b', kind: 'packages'}
    ]}
  })
  await page.locator(card).waitFor()
  assert.equal(await page.locator('#app .grid > .card').count(), 2)
  assert.equal(await page.locator(card + ' .desc').textContent(), '<b>literal</b>')
  assert.equal(await page.locator(card + ' .desc b').count(), 0)
  assert.equal(await page.locator('#sb-nav a[href="#/packages/repos"] .count').textContent(), '3')
  assert.match(await page.locator('#app a[href="#/packages/repos"]').first().textContent(), /3/)
  await page.locator('#sb-filter').fill('pkg-')
  await page.waitForFunction(() => document.querySelectorAll('#sb-nav a[href^="#/projects/pkg-"]').length === 3)
  assert.deepEqual(await page.locator('#sb-nav a[href^="#/projects/pkg-"] .label').allTextContents(), ['pkg-a', 'pkg-b', 'pkg-z'])
})

for (const status of [429, 503]) {
  test('bootstrap overload avoids fallback requests and allows manual retry ' + status, async t => {
    const calls = []
    const page = await open(t, path => {
      if (path.startsWith('/api/')) calls.push(path)
      if (path === '/api/v1/bootstrap') return {status, headers: {'Retry-After': '1'}, json: {}}
    }, '#/', null, null, cookieHint)
    const retry = page.locator('#app button.primary')
    await retry.waitFor()
    assert.deepEqual(calls, ['/api/v1/bootstrap'])
    await retry.click()
    await page.locator(card).waitFor()
  })
}

for (const embedded of [true, false]) {
  test('personal document ' + (embedded ? 'uses embedded data once' : 'falls back to bootstrap on missing data'), async t => {
    const calls = []
    const page = await open(t, path => {
      if (/^\/api\/v1\/(bootstrap|projects|me|groups|systeminfo)$/.test(path)) calls.push(path)
      if (path === '/api/v1/bootstrap') return {json: initialData('fallback')}
    }, '#/', null, null, null, embedded ? initialData('embedded') : null)
    await page.locator(card).waitFor()
    assert.equal(await page.locator('#user-menu .who b').textContent(), embedded ? 'embedded' : 'fallback')
    assert.equal(await page.locator('#session-data').count(), 0)
    assert.deepEqual(calls, embedded ? [] : ['/api/v1/bootstrap'])
    await page.evaluate(() => route())
    assert.equal(calls.filter(path => path === '/api/v1/projects').length, 1)
  })
}

test('session change during document loading discards embedded projects', async t => {
  const page = await open(t, () => {}, '#/', async (file, page) => {
    if (file === 'app.js') await page.evaluate(() => localStorage.setItem('anchorage.authEpoch', 'changed'))
  }, null, null, {...initialData('old'), projects: [{name: 'private-previous'}]})
  await page.locator(card).waitFor()
  assert.equal(await page.locator('#user-menu .who b').textContent(), 'tester')
  assert.equal(await page.locator('a[href="#/projects/private-previous"]').count(), 0)
})

test('embedded project link navigates before the main script arrives', async t => {
  let clicked = false
  const calls = []
  const page = await open(t, path => { calls.push(path) }, '#/', async (file, page) => {
    if (file !== 'app.js') return
    const link = page.locator('.early-overview a.card')
    await link.click()
    clicked = page.url().endsWith('#/projects/demo')
  }, null, null, initialData('tester'))
  assert.ok(clicked)
  await page.waitForLoadState('networkidle')
  assert.deepEqual(calls.filter(path => /^\/api\/v1\/(bootstrap|projects|groups|me|systeminfo)$/.test(path)), [])
  assert.equal(calls.filter(path => path === '/api/v1/projects/demo').length, 1)
  await page.locator('#app .tabs a[href="#/projects/demo/members"]').waitFor()
  assert.equal(await page.locator('.early-overview').count(), 0)
})

test('service links keep their order and keyboard focus when details arrive', async t => {
  const data = initialData('tester')
  data.groups = [{id: 1, name: 'first'}]
  data.projects.push({name: 'other', group_id: 1, description: '<img src=x>'}, {name: 'pkg', kind: 'packages'})
  const page = await open(t, () => {}, '#/', async (file, page) => {
    if (file !== 'app.js') return
    const links = page.locator('.early-overview a.card')
    await links.first().focus()
    await links.first().evaluate(link => {
      window.firstLink = link
      window.firstTitle = link.firstElementChild
      window.firstGrid = link.parentNode
      window.detached = false
      new MutationObserver(records => {
        for (const record of records) for (const n of record.removedNodes) {
          if (n.contains(link) || n === window.firstGrid) window.detached = true
        }
      }).observe(document.querySelector('#app'), {subtree: true, childList: true})
    })
    assert.deepEqual(await links.locator('.name').allTextContents(), ['other', 'demo'])
    assert.equal(await links.locator('img').count(), 0)
  }, null, null, data)
  await page.locator(card + ' .stats').waitFor()
  assert.deepEqual(await page.locator('#app a.card .name').allTextContents(), ['other', 'demo'])
  assert.equal(await page.evaluate(() => document.activeElement.getAttribute('href')), '#/projects/other')
  assert.ok(await page.evaluate(() => !window.detached && window.firstLink === document.activeElement &&
    window.firstLink.parentNode === window.firstGrid && window.firstLink.firstElementChild === window.firstTitle))
  assert.equal(await page.locator('#app .grid .card .stats').count(), 2)
  assert.equal(await page.locator('#app .grid .card .badge').count(), 2)
})

test('sign out in another tab removes early links while scripts are pending', async t => {
  const page = await open(t, () => {}, '#/', async (file, page) => {
    if (file !== 'app.js') return
    const links = page.locator('.early-overview a.card')
    await links.first().waitFor()
    const tab = await page.context().newPage()
    try {
      await tab.route('**/*', route => route.fulfill({contentType: 'text/html', body: '<title>session</title>'}))
      await tab.goto(origin)
      await tab.evaluate(() => localStorage.setItem('anchorage.authEpoch', 'changed'))
      await links.first().waitFor({state: 'detached'})
    } finally { await tab.close() }
  }, null, null, {...initialData('old'), projects: [{name: 'private-previous'}]})
  await page.locator(card).waitFor()
  assert.equal(await page.locator('a[href="#/projects/private-previous"]').count(), 0)
})

test('robot tab discards embedded cookie data before loading the app', async t => {
  const page = await open(t, path => {
    if (path === '/api/v1/me') return {json: {name: 'demo', kind: 'robot'}}
  }, '#/', async (file, page) => {
    if (file !== 'app.js') return
    await page.waitForFunction(() => document.readyState === 'interactive')
    assert.equal(await page.locator('#session-data, .early-overview').count(), 0)
  }, () => sessionStorage.setItem('anchorage.auth', 'Robot ZGVtbzp0ZXN0'), null, initialData('cookie-user'))
  await page.locator(card).waitFor()
  assert.match(await page.locator('#user-menu-btn').innerText(), /demo/)
})

test('overview defers auth and upstream until the corresponding action', async t => {
  const loaded = []
  const page = await open(t, () => {}, '#/', file => {
    if (['admin-auth.js', 'upstream.js'].includes(file)) loaded.push(file)
  }, null, null, initialData('tester'))
  await page.locator(card + ' .stats').waitFor()
  assert.deepEqual(loaded, [])
  await page.locator('#user-menu-btn').click()
  await page.locator('#user-menu button').filter({hasText: 'CLI'}).click()
  await page.locator('dialog[open] #cli-title').waitFor()
  assert.deepEqual(loaded, ['admin-auth.js'])
  await page.keyboard.press('Escape')
  await page.locator(card).click()
  await page.waitForFunction(() => PROJECT_SETTINGS_SECTIONS.some(s => s.key === 'upstream'))
  await page.evaluate(() => Promise.all([loadAdminScript('admin-auth'), loadAdminScript('upstream')]))
  assert.deepEqual(loaded, ['admin-auth.js', 'upstream.js'])
})

test('login fetches SSO providers with no user session', async t => {
  const page = await open(t, path => {
    if (path === '/api/v1/me') return {status: 401, json: {}}
    if (path === '/api/v1/auth/providers') return {json: [{name: 'OIDC', type: 'oidc', login_url: '/api/v1/auth/oidc/1/start'}]}
  }, '#/login')
  await page.locator('a.sso-btn[href^="/api/v1/auth/oidc/1/start"]').waitFor()
})

test('image repositories load while the import script is pending', async t => {
  let release
  const gate = new Promise(resolve => { release = resolve })
  const page = await open(t, path => {
    if (path.endsWith('/repositories')) return {json: {items: []}}
  }, '#/', file => file === 'upstream.js' ? gate : undefined)
  try {
    await page.locator(card).click()
    await page.locator('#app [aria-live="polite"] .state').waitFor()
    assert.equal(await page.evaluate(() => typeof importImageButton), 'undefined')
  } finally { release() }
  await page.waitForFunction(() => typeof importImageButton === 'function')
})

test('policy form ignores a module delivered after a session change', async t => {
  let release, started
  const gate = new Promise(resolve => { release = resolve })
  const pending = new Promise(resolve => { started = resolve })
  const page = await open(t, () => {}, '#/', file => {
    if (file === 'admin-auth.js') {
      started()
      return gate
    }
  })
  await page.locator(card).waitFor()
  const form = page.evaluate(async () => {
    const body = document.createElement('div')
    document.body.append(body)
    await tabSettings({name: 'demo'}, body, false)
    return body.childElementCount
  })
  try {
    await Promise.race([pending, delay(2000).then(() => { throw Error('missing auth script') })])
    await page.evaluate(() => nextSession())
  } finally { release() }
  assert.equal(await form, 0)
})

test('overview replaces early links if they no longer match current project data', async t => {
  const page = await open(t, () => {}, '#/', async (file, page) => {
    if (file !== 'app.js') return
    const link = page.locator('.early-overview a.card')
    await link.evaluate(el => { el.href = '#/projects/outdated' })
  }, null, null, initialData('tester'))
  await page.locator(card + ' .stats').waitFor()
  assert.equal(await page.locator('a[href="#/projects/outdated"]').count(), 0)
  assert.equal(await page.locator('#app .grid a.card').count(), 1)
})

test('a sign-in during navigation invalidates the arriving HTML', async t => {
  const page = await open(t, () => {}, '#/', async (file, page) => {
    if (file !== 'app.js') return
    await page.waitForFunction(() => document.readyState === 'interactive')
    assert.equal(await page.locator('#session-data, .early-overview').count(), 0)
  }, () => localStorage.setItem('anchorage.authEpoch', String(Date.now()) + '.123'), null,
  {...initialData('old'), projects: [{name: 'private-previous'}]})
  await page.locator(card).waitFor()
  assert.equal(await page.locator('#user-menu .who b').textContent(), 'tester')
  assert.equal(await page.locator('a[href="#/projects/private-previous"]').count(), 0)
})

test('direct project navigation does not expose the overview or repeat its requests', async t => {
  const calls = []
  const page = await open(t, path => { calls.push(path) }, '#/projects/demo', async (file, page) => {
    if (file !== 'app.js') return
    await page.waitForFunction(() => document.readyState === 'interactive')
    assert.equal(await page.locator('.early-overview').count(), 0)
  }, null, null, initialData('tester'))
  await page.locator('#app .tabs a[href="#/projects/demo/members"]').waitFor()
  await page.waitForLoadState('networkidle')
  assert.deepEqual(calls.filter(path => /^\/api\/v1\/(bootstrap|projects|groups|me|systeminfo)$/.test(path)), [])
  assert.equal(calls.filter(path => path === '/api/v1/projects/demo').length, 1)
})

test('repository list overlaps access check and stays hidden on project denial', async t => {
  let release, requests = 0
  const gate = new Promise(resolve => { release = resolve })
  const page = await open(t, async path => {
    if (path === '/api/v1/projects/demo') {
      await gate
      return {status: 404, json: {}}
    }
    if (path === '/api/v1/projects/demo/repositories') {
      requests++
      return {json: {items: [{name: 'restricted-image'}], total: 1}}
    }
  })
  await page.locator(card).click()
  try {
    await page.waitForFunction(() => performance.getEntriesByType('resource').some(r => r.name.includes('/demo/repositories?')))
    assert.doesNotMatch(await page.locator('#app').innerText(), /restricted-image/)
  } finally { release() }
  await page.waitForFunction(() => !state.pages && !inflightGets.size)
  assert.doesNotMatch(await page.locator('#app').innerText(), /restricted-image/)
  assert.equal(requests, 1)
})

test('repository list ignores a response that arrives after a session change', async t => {
  let release
  const gate = new Promise(resolve => { release = resolve })
  const page = await open(t, async path => {
    if (path === '/api/v1/projects/demo/repositories') {
      await gate
      return {json: {items: [{name: 'former-user-image', count: 1}], total: 1}}
    }
  })
  await page.locator(card).click()
  try {
    await page.locator('#app .tabs a.active[href="#/projects/demo/images"]').waitFor()
    await page.evaluate(() => nextSession())
  } finally { release() }
  await page.waitForFunction(() => !inflightGets.size)
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(resolve)))
  assert.equal(await page.locator('#app a.repo-link').count(), 0)
})
