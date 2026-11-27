import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { build } from 'vite'
import { chromium } from 'playwright'

const root = fileURLToPath(new URL('../', import.meta.url))
const hookPath = fileURLToPath(new URL('../src/hooks/useOperationProgress.ts', import.meta.url))
let browser
let script

before(async () => {
  // 编译真实 Hook，验证流结束与节流回调共同作用时的浮层生命周期。
  const result = await build({
    configFile: false,
    root,
    logLevel: 'silent',
    define: { 'process.env.NODE_ENV': '"production"' },
    plugins: [{
      name: 'operation-progress-harness',
      enforce: 'pre',
      resolveId(id, importer) {
        if (id === 'virtual:operation-progress-harness') return '\0operation-progress-harness'
        if (id === '../api' && importer === hookPath) return '\0operation-progress-api'
      },
      load(id) {
        if (id === '\0operation-progress-api') return 'export const getAdminKey = () => ""; export const resetAdminAuthState = () => {}'
        if (id !== '\0operation-progress-harness') return
        return `
          import { createElement } from 'react'
          import { createRoot } from 'react-dom/client'
          import { useOperationProgress } from ${JSON.stringify(hookPath)}
          function Harness() {
            const { operationProgress, operationResults, runStreamingOperation } = useOperationProgress(true)
            window.__state = { operationProgress, operationResults }
            window.__run = () => {
              window.__outcome = 'pending'
              runStreamingOperation('/operation', {}, 'Batch progress').then(
                result => { window.__result = result; window.__outcome = 'resolved' },
                error => { window.__outcome = error.message },
              )
            }
            return operationProgress ? createElement('aside', { role: 'status' }, operationProgress.title) : null
          }
          createRoot(document.getElementById('root')).render(createElement(Harness))
        `
      },
    }],
    build: {
      write: false,
      emptyOutDir: false,
      minify: false,
      lib: { entry: 'virtual:operation-progress-harness', formats: ['iife'], name: 'OperationProgressHarness' },
      rollupOptions: { input: 'virtual:operation-progress-harness' },
    },
  })
  const bundle = Array.isArray(result) ? result[0] : result
  script = bundle.output.find(item => item.type === 'chunk').code
  browser = await chromium.launch({ headless: true })
})

after(async () => { await browser?.close() })

async function fixture(t, action) {
  const page = await browser.newPage()
  page.setDefaultTimeout(2_000)
  t.after(async () => { await page.close() })
  await page.route('http://operation-progress.test/**', route => route.fulfill({ contentType: 'text/html', body: '<div id="root"></div>' }))
  await page.goto('http://operation-progress.test/')
  await page.evaluate(action => {
    const encoder = new TextEncoder()
    window.fetch = async () => new Response(new ReadableStream({ start(controller) { window.__stream = controller } }))
    window.__event = (type, endLine = true, space = true) => {
      const event = { type, action, current: type === 'start' ? 0 : 1, total: 1, success: type === 'start' ? 0 : 1 }
      if (type === 'progress') Object.assign(event, { account_id: 1, status: 'success', message: 'done' })
      window.__stream.enqueue(encoder.encode('data:' + (space ? ' ' : '') + JSON.stringify(event) + (endLine ? '\n\n' : '')))
    }
  }, action)
  await page.addScriptTag({ content: script })
  await page.waitForFunction(() => Boolean(window.__state))
  await page.evaluate(() => window.__run())
  await page.waitForFunction(() => Boolean(window.__stream))
  await page.evaluate(() => window.__event('start'))
  await page.getByRole('status').waitFor()
  return page
}

for (const action of ['batch_test', 'traecn_batch_checkin']) {
  test(`${action} closes progress when finished and keeps detailed results`, async t => {
    const page = await fixture(t, action)
    await page.evaluate(() => {
      window.__event('progress')
      window.__event('complete')
      window.__stream.close()
    })
    await page.waitForFunction(() => window.__outcome === 'resolved')
    await page.getByRole('status').waitFor({ state: 'hidden' })
    const state = await page.evaluate(() => window.__state)
    assert.equal(state.operationProgress, null)
    assert.equal(state.operationResults.action, action)
    assert.equal(state.operationResults.results.length, 1)
  })
}

test('a final completion frame without a newline is still processed', async t => {
  const page = await fixture(t, 'batch_test')
  await page.evaluate(() => {
    window.__event('progress')
    window.__event('complete', false, false)
    window.__stream.close()
  })
  await page.waitForFunction(() => window.__outcome === 'resolved')
  assert.equal(await page.evaluate(() => window.__result?.type), 'complete')
  await page.getByRole('status').waitFor({ state: 'hidden' })
})

for (const broken of [false, true]) {
  test(`${broken ? 'broken stream' : 'incomplete EOF'} clears pending progress without reopening it`, async t => {
    const page = await fixture(t, 'traecn_batch_checkin')
    await page.evaluate(broken => {
      window.__event('progress')
      if (broken) window.__stream.error(new Error('connection reset'))
      else window.__stream.close()
    }, broken)
    await page.waitForFunction(() => window.__outcome !== 'pending')
    await page.getByRole('status').waitFor({ state: 'hidden' })
    // 等待已排队的 200ms 节流回调，确认它不会重新打开浮层。
    await page.waitForTimeout(350)
    assert.equal(await page.getByRole('status').count(), 0)
    assert.equal(await page.evaluate(() => window.__state.operationResults), null)
  })
}
