import { once } from 'node:events'
import { createServer } from 'node:http'

// Script each expected request. An unexpected retry must fail, not silently get
// a plausible answer. "hold" keeps a real streaming response open until cancel.
export async function mockOllama() {
  const replies = []
  const requests = []
  const server = createServer(async (req, res) => {
    if (req.method === 'GET' && req.url === '/api/tags') {
      return res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify({
        models: ['xuan-test', 'qwen3.5:9b-mlx', 'mock:cloud'].map(name => ({ name })),
      }))
    }
    if (req.method !== 'POST' || req.url !== '/api/chat') {
      return res.writeHead(404).end()
    }
    let body
    try {
      req.setEncoding('utf8')
      let raw = ''
      for await (const chunk of req) raw += chunk
      body = JSON.parse(raw)
    } catch {
      return res.writeHead(400).end()
    }
    const call = { body, cancelled: false }
    requests.push(call)
    res.on('close', () => { call.cancelled = !res.writableEnded })
    const reply = replies.shift()
    if (!reply || body.stream !== true || body.model !== (reply.model ?? 'xuan-test')) {
      return res.writeHead(400).end('Unexpected model call')
    }

    res.writeHead(200, { 'content-type': 'application/x-ndjson' })
    const send = (message, done = false) => res.write(JSON.stringify({
      model: body.model,
      message: { role: 'assistant', content: '', ...message },
      done,
    }) + '\n')
    for (const content of reply.chunks ?? []) send({ content })
    if (reply.tool) send({ tool_calls: [{ function: reply.tool }] })
    if (!reply.hold) {
      send({}, true)
      res.end()
    }
  })
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  return {
    url: `http://127.0.0.1:${server.address().port}`,
    enqueue: reply => replies.push(reply),
    requests,
    close() {
      server.close()
      server.closeAllConnections()
    },
  }
}
