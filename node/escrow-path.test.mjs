import { test } from 'node:test'
import assert from 'node:assert/strict'
import { RigePay } from './index.mjs'

function recorder() {
  const calls = []
  const fetchImpl = async (url, init) => {
    calls.push({ url: new URL(String(url)), init })
    return new Response(JSON.stringify({ status: 'success', data: {} }), { status: 200 })
  }
  return { calls, client: new RigePay({ token: 'k', fetchImpl }) }
}

const HOSTILE = 'e1/../../admin?x=1#frag'

test('an id can never change the path or add a query, whichever escrow call it goes into', async () => {
  const { calls, client } = recorder()

  await client.escrows.get(HOSTILE)
  await client.escrows.events(HOSTILE)
  await client.escrows.fund(HOSTILE, {})
  await client.escrows.cancel(HOSTILE, {})
  await client.escrows.listProofs(HOSTILE)
  await client.escrows.finalizeProof(HOSTILE, HOSTILE, {})
  await client.escrows.proofDownload(HOSTILE, HOSTILE)
  await client.escrows.disputes.get(HOSTILE, HOSTILE)
  await client.escrows.disputes.concede(HOSTILE, HOSTILE, {})

  assert.equal(calls.length, 9)
  for (const { url } of calls) {
    assert.ok(url.pathname.startsWith('/api/v1/escrows/'), url.pathname)
    assert.equal(url.search, '', `the id leaked into the query string: ${url.href}`)
    assert.equal(url.hash, '', `the id leaked into the fragment: ${url.href}`)
    assert.ok(!url.pathname.includes('/../') && !url.pathname.endsWith('/..'), `path traversal: ${url.pathname}`)
    assert.ok(!url.pathname.includes('/admin'), `the id escaped into another route: ${url.pathname}`)
  }
})

test('ordinary ids are unchanged', async () => {
  const { calls, client } = recorder()
  await client.escrows.get('esc_123')
  await client.escrows.disputes.get('esc_123', 'dsp_9')
  assert.equal(calls[0].url.pathname, '/api/v1/escrows/esc_123')
  assert.equal(calls[1].url.pathname, '/api/v1/escrows/esc_123/disputes/dsp_9')
})

test('empty and dot-only ids are refused instead of being normalised into another route', () => {
  const { calls, client } = recorder()
  for (const bad of ['', '.', '..']) {
    assert.throws(() => client.escrows.get(bad), TypeError, `get(${JSON.stringify(bad)})`)
    assert.throws(() => client.escrows.disputes.get('esc_1', bad), TypeError, `dispute id ${JSON.stringify(bad)}`)
  }
  assert.equal(calls.length, 0, 'no request may be sent for a refused id')
})
