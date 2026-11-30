import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { chromium } from 'playwright'
import { createServer } from 'vite'
import en from '../src/locales/en.json' with { type: 'json' }

const policyPath = '/api/admin/purge-policies'
const keys = [{ id: 11, name: 'First key' }, { id: 22, name: 'Second key' }]
const policies = keys.map(({ id, name }) => ({
  api_key_id: id, api_key_name: name, enabled: true, mode: 'enforce', target: 'system',
  marker: '[gw-policy]', prefix: '', template: `Instructions for ${name}`, template_bytes: 26,
  version: 1, updated_at: '2026-11-01T00:00:00Z',
}))
let app, browser

before(async () => {
  process.env.VITE_APP_VERSION = 'dev'
  app = await createServer({
    root: fileURLToPath(new URL('../', import.meta.url)), logLevel: 'error',
    server: { host: '127.0.0.1', port: 0, hmr: false },
  })
  await app.listen()
  browser = await chromium.launch()
})

after(async () => {
  await browser?.close()
  await app?.close()
})

async function fixture(t, handleFirst) {
  const page = await browser.newPage()
  const writes = []
  const errors = []
  t.after(async () => {
    await page.close()
    assert.deepEqual(errors, [])
  })
  page.on('pageerror', error => errors.push(error.message))
  await page.addInitScript(() => {
    localStorage.setItem('lang', 'en')
    localStorage.setItem('admin_key', 'fixture-admin')
    localStorage.setItem('codex2api:first_setup_review_done_v1', '1')
  })
  await page.route('**/api/**', async route => {
    const request = route.request()
    const { pathname } = new URL(request.url())
    if (pathname === '/api/admin/keys') return route.fulfill({ json: { keys } })
    if (pathname === policyPath) return route.fulfill({ json: { policies, key_count: 2, has_global: false } })
    if (pathname === `${policyPath}/0`) return route.fulfill({ json: { policy: null } })
    if (pathname === `${policyPath}/11`) return handleFirst(route)
    if (pathname === `${policyPath}/22`) {
      const policy = policies[1]
      if (request.method() === 'PUT') {
        const body = request.postDataJSON()
        writes.push(body)
        return route.fulfill({ json: { policy: { ...policy, ...body, version: 2 } } })
      }
      return route.fulfill({ json: { policy } })
    }
    if (['/api/admin/bootstrap-status', '/api/admin/health', '/api/admin/settings/visible-channels', '/api/branding'].includes(pathname)) {
      return route.fulfill({ json: {} })
    }
    errors.push(`${request.method()} ${pathname}`)
    return route.fulfill({ status: 404, json: { error: 'Unexpected request' } })
  })
  await page.goto(`http://127.0.0.1:${app.httpServer.address().port}/admin/prompt-injection`)
  await page.getByRole('heading', { name: en.promptInjection.title }).waitFor()
  return {
    page, writes,
    template: page.getByRole('textbox', { name: en.promptInjection.template, exact: true }),
    save: page.getByRole('button', { name: en.common.save, exact: true }),
    select: async (from, to) => {
      await page.locator('button[data-slot="select-trigger"]').filter({ hasText: from }).click()
      await page.getByRole('option', { name: to }).click()
    },
  }
}

test('a delayed detail response cannot replace the draft for a different key', async t => {
  const first = Promise.withResolvers()
  const deliverFirst = Promise.withResolvers()
  t.after(() => deliverFirst.resolve())
  const { page, writes, template, save, select } = await fixture(t, async route => {
    first.resolve()
    await deliverFirst.promise
    return route.fulfill({ json: { policy: policies[0] } })
  })
  await select(en.promptInjection.globalOption, '#11 First key')
  await first.promise
  await select('#11 First key', '#22 Second key')
  await page.waitForFunction(value => document.querySelector('textarea')?.value === value, policies[1].template)
  const stale = page.waitForResponse(`**${policyPath}/11`)
  deliverFirst.resolve()
  await (await stale).finished()
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))))
  assert.equal(await template.inputValue(), policies[1].template)

  await template.fill('Updated second key instructions')
  await save.click()
  await page.getByText(en.promptInjection.saved, { exact: true }).waitFor()
  assert.equal(writes.length, 1)
  assert.equal(writes[0].template, 'Updated second key instructions')
})

test('failed detail retrieval keeps the form read-only', async t => {
  const { page, writes, template, save, select } = await fixture(t, route =>
    route.fulfill({ status: 503, json: { error: 'Policy detail unavailable' } }),
  )
  await select(en.promptInjection.globalOption, '#11 First key')
  await page.getByRole('alert').filter({ hasText: 'Policy detail unavailable' }).waitFor()
  assert.equal(await template.isDisabled(), true)
  assert.equal(await save.isDisabled(), true)
  assert.equal(await page.getByRole('button', { name: en.promptInjection.remove }).isDisabled(), true)
  assert.equal(writes.length, 0)
})
