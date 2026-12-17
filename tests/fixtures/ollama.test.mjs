import assert from 'node:assert/strict'
import test from 'node:test'
import { mockOllama } from './ollama.mjs'

test('Ollama mock streams UTF-8 text, tool calls and cancellation', async t => {
  const mock = await mockOllama()
  t.after(mock.close)
  const stream = signal => fetch(mock.url + '/api/chat', {
    method: 'POST',
    body: JSON.stringify({ model: 'xuan-test', stream: true, messages: [] }),
    signal,
  })
  const tool = { name: 'lookup', arguments: { q: '雨水' } }
  mock.enqueue({ chunks: ['春', '天'], tool })
  const text = await (await stream()).text()
  const events = text.trim().split('\n').map(line => JSON.parse(line))
  assert.equal(events.map(e => e.message.content).join(''), '春天')
  assert.deepEqual(events[2].message.tool_calls[0].function, tool)
  assert.equal(events.at(-1).done, true)

  mock.enqueue({ chunks: ['等待停止'], hold: true })
  const controller = new AbortController()
  const response = await stream(controller.signal)
  const { value } = await response.body.getReader().read()
  assert.match(new TextDecoder().decode(value), /等待停止/)
  controller.abort()
  await t.waitFor(() => assert.equal(mock.requests[1].cancelled, true))
  assert.equal((await stream()).status, 400)
})
