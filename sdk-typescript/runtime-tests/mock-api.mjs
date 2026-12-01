/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// Local stand-in for the Daytona API and one sandbox's toolbox, shaped after
// contract/api-openapi.json and contract/toolbox-openapi.json. The runtime
// compatibility tests point every runtime at it, so they need no network
// beyond the package registry and no credentials.
//
// API (axios transport)
//   GET  /sandboxes/search                  -> SandboxSearchPage with one `running`
//                                              sandbox (the list's first read)
//   GET  /sandboxes                         -> SandboxPage with the same sandbox
//   GET  /sandboxes/{id}                    -> that Sandbox, or a 404 ErrorBody
//   POST /sandboxes/{id}/access-token       -> 201 SandboxAccessToken
//   POST /build-contexts                    -> 201 BuildContextUpload, one part
//                                              whose URL is PUT /storage/{id}
//   PUT  /storage/{id}                      -> the part (no credential or SDK
//                                              headers, like a pre-signed URL)
//   POST /build-contexts/{id}/complete      -> 200 when the stored archive has the
//                                              sha256 declared and the entry
//                                              `.daytona-context/1/hello.txt` (the
//                                              first local directory) with HELLO;
//                                              400 otherwise
//   POST /images                            -> 202 CreateImageResponse
//   GET  /images/{id}                       -> the ready image (ImageListItem)
// Toolbox, under the sandbox's `toolbox_proxy_url` (`/toolbox/{id}`)
//   GET  /files?path=/                      -> [FileInfo] (axios transport)
//   GET  /files/watch?path=/                -> SSE `start`, one `fs` event, then
//                                              held open until the client aborts
//                                              (fetch transport + ReadableStream
//                                              + AbortController)
//   GET  /files/info?path=/hello.txt        -> FileInfo (axios transport)
//   POST /files/bulk-download               -> multipart/form-data with one `file`
//                                              part per requested path (axios,
//                                              a file transfer with a JSON body)
//
// Every API request must carry `Authorization: Bearer <MOCK_API_KEY>`; every
// toolbox request the sandbox access token minted above. Every request must
// also carry `X-Daytona-SDK-Version: <MOCK_SDK_VERSION>`: run-all.sh stamps a
// version unique to the run into the packed tarball, so a runtime that loaded
// any other build of @daytona/sdk fails every call instead of passing on the
// wrong code. CORS is open for the browser runtime.
//
// Prints `LISTENING <port>` on stdout once bound (MOCK_API_PORT, default 0 =
// a free port). With MOCK_TLS_CERT and MOCK_TLS_KEY (PEM files) it also serves
// the same routes over HTTPS on a second free port and prints
// `LISTENING_TLS <port>` (some runtimes reuse connections only over TLS).

import { createHash, randomBytes } from 'node:crypto'
import { readFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { createServer as createTlsServer } from 'node:https'

const API_KEY = process.env.MOCK_API_KEY
const SDK_VERSION = process.env.MOCK_SDK_VERSION
if (!API_KEY || !SDK_VERSION) {
  console.error('MOCK_API_KEY and MOCK_SDK_VERSION are required (run via run-all.sh)')
  process.exit(2)
}
const PORT = Number(process.env.MOCK_API_PORT || 0)

// Mirrored by runtime-checks.mjs.
const SANDBOX_ID = '7c0d5f8e-2b1a-4c3d-9e8f-0a1b2c3d4e5f'
const SANDBOX_TOKEN = `sbx_${randomBytes(16).toString('hex')}`

function sandbox(origin) {
  return {
    id: SANDBOX_ID,
    name: 'runtime-test',
    status: 'running',
    class: 'linux',
    cpu: 1,
    cores_max: 1,
    memory_mib: 1024,
    disk_mib: 2048,
    port_map: [],
    region_id: 'local',
    labels: { purpose: 'runtime-test' },
    image_ref: 'alpine:3.20',
    created_at: '2026-01-01T00:00:00Z',
    toolbox_proxy_url: `${origin}/toolbox`,
  }
}

const FILE_INFO = {
  name: 'hello.txt',
  path: '/hello.txt',
  size: 12,
  mode: '-rw-r--r--',
  modTime: 'Thu Jan  1 00:00:00 UTC 2026',
  modifiedAt: '2026-01-01T00:00:00Z',
  isDir: false,
  owner: '1000',
  group: '1000',
  permissions: '0644',
}

// The content of /hello.txt (FILE_INFO.size bytes).
const HELLO = 'hello world\n'
const BULK_BOUNDARY = 'DAYTONA-FILE-BOUNDARY'

function sendBulkDownload(req, res) {
  const chunks = []
  req.on('data', (chunk) => chunks.push(chunk))
  req.on('end', () => {
    let paths
    try {
      paths = JSON.parse(Buffer.concat(chunks).toString('utf8')).paths
    } catch {
      paths = undefined
    }
    if (!Array.isArray(paths) || paths.length === 0 || !paths.every((path) => path === '/hello.txt')) {
      sendError(res, 400, 'BAD_REQUEST', 'the mock serves a bulk read of /hello.txt only', 'DAYTONA_DAEMON')
      return
    }
    const parts = paths.map((path) => `--${BULK_BOUNDARY}\r\nContent-Disposition: form-data; name="file"; filename="${path}"\r\nContent-Type: application/octet-stream\r\n\r\n${HELLO}\r\n`)
    const body = Buffer.from(`${parts.join('')}--${BULK_BOUNDARY}--\r\n`)
    res.writeHead(200, { ...CORS, 'content-type': `multipart/form-data; boundary=${BULK_BOUNDARY}`, 'content-length': String(body.length) })
    res.end(body)
  })
}

// Build contexts by id: what was declared and the bytes PUT to storage.
const contexts = new Map()
const IMAGE_ID = 'img_runtime_test'

function readBody(req, done) {
  const chunks = []
  req.on('data', (chunk) => chunks.push(chunk))
  req.on('end', () => done(Buffer.concat(chunks)))
}

/** The content of `name` in a ustar archive, or undefined. */
function tarEntry(archive, name) {
  for (let offset = 0; offset + 512 <= archive.length;) {
    const header = archive.subarray(offset, offset + 512)
    if (header.every((byte) => byte === 0)) return undefined
    const field = (start, length) => header.subarray(start, start + length).toString('latin1').replace(/\0.*$/s, '')
    const prefix = field(345, 155)
    const entryName = prefix ? `${prefix}/${field(0, 100)}` : field(0, 100)
    const size = Number.parseInt(field(124, 12).trim() || '0', 8)
    if (entryName.replace(/^\.\//, '') === name) return archive.subarray(offset + 512, offset + 512 + size).toString('utf8')
    offset += 512 + Math.ceil(size / 512) * 512
  }
  return undefined
}

function imageWire(origin) {
  return {
    id: IMAGE_ID, name: 'runtime-test', anonymous: false, class: 'linux', cursor: 'i1',
    created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
    region_id: 'local', region_ids: ['local'], retention: 'permanent', origin,
    status: 'ready', format_version: 2, format_outdated: false, platform: false, default: false, deprecated: false,
  }
}

const CORS = {
  'access-control-allow-origin': '*',
  'access-control-allow-methods': 'GET, POST, PATCH, DELETE, OPTIONS',
  'access-control-max-age': '600',
}

function send(res, status, body) {
  res.writeHead(status, { 'content-type': 'application/json', ...CORS })
  res.end(body === undefined ? '' : JSON.stringify(body))
}

function sendError(res, status, code, message, source = 'DAYTONA_API') {
  send(res, status, { code, message, source })
}

function sendWatchStream(req, res) {
  res.writeHead(200, { 'content-type': 'text/event-stream', 'cache-control': 'no-cache', ...CORS })
  res.write('event: start\ndata: {}\n\n')
  const event = { type: 'create', name: 'hello.txt', isDir: false, timestamp: Date.now() }
  res.write(`event: fs\ndata: ${JSON.stringify(event)}\n\n`)
  // Held open: the client has to abort it. A runtime whose AbortController
  // does not reach the connection hangs here instead of passing.
  const keepalive = setInterval(() => res.write(': keepalive\n\n'), 1000)
  req.on('close', () => clearInterval(keepalive))
}

// Declares 1 MiB and sends 16 bytes, then nothing: a client that checks the
// declared length refuses it at once, one that buffers first hangs here
// (the runtime check has its own deadline).
function sendOversizedDownload(req, res) {
  res.writeHead(200, { ...CORS, 'content-type': 'application/octet-stream', 'content-length': String(1 << 20) })
  res.write('x'.repeat(16))
  const hangUp = setTimeout(() => res.destroy(), 15_000)
  req.on('close', () => clearTimeout(hangUp))
}

function handle(req, res) {
  const url = new URL(req.url || '/', 'http://mock.invalid')
  const path = url.pathname
  if (req.method === 'OPTIONS') {
    res.writeHead(204, { ...CORS, 'access-control-allow-headers': req.headers['access-control-request-headers'] || '' })
    res.end()
    return
  }
  // A pre-signed storage URL: sent outside the SDK's transports, so with no
  // SDK headers and no credential.
  const storage = path.match(/^\/storage\/([^/]+)$/)
  if (storage && req.method === 'PUT') {
    const context = contexts.get(decodeURIComponent(storage[1]))
    if (!context) return sendError(res, 404, 'NOT_FOUND', 'no such upload')
    readBody(req, (body) => {
      context.stored = body
      res.writeHead(200, CORS)
      res.end()
    })
    return
  }

  const sdkVersion = req.headers['x-daytona-sdk-version']
  if (sdkVersion !== SDK_VERSION) {
    sendError(res, 400, 'BAD_REQUEST', `request came from @daytona/sdk ${sdkVersion ?? '<no X-Daytona-SDK-Version>'}, expected the build under test ${SDK_VERSION}`)
    return
  }

  const toolbox = path.match(/^\/toolbox\/([^/]+)(\/.*)?$/)
  if (toolbox) {
    if (decodeURIComponent(toolbox[1]) !== SANDBOX_ID) {
      sendError(res, 404, 'NOT_FOUND', `no sandbox ${toolbox[1]}`, 'DAYTONA_PROXY')
      return
    }
    if (req.headers.authorization !== `Bearer ${SANDBOX_TOKEN}`) {
      sendError(res, 401, 'UNAUTHORIZED', 'missing or invalid sandbox access token', 'DAYTONA_PROXY')
      return
    }
    const route = toolbox[2] || '/'
    if (req.method === 'GET' && route === '/files' && url.searchParams.get('path') === '/') return send(res, 200, [FILE_INFO])
    if (req.method === 'GET' && route === '/files/watch' && url.searchParams.get('path') === '/') return sendWatchStream(req, res)
    if (req.method === 'GET' && route === '/files/download' && url.searchParams.get('path') === '/big.bin') return sendOversizedDownload(req, res)
    if (req.method === 'GET' && route === '/files/info' && url.searchParams.get('path') === '/hello.txt') return send(res, 200, FILE_INFO)
    if (req.method === 'POST' && route === '/files/bulk-download') return sendBulkDownload(req, res)
    sendError(res, 404, 'NOT_FOUND', `the mock does not serve ${req.method} ${route}${url.search}`, 'DAYTONA_DAEMON')
    return
  }

  if (req.headers.authorization !== `Bearer ${API_KEY}`) {
    sendError(res, 401, 'UNAUTHORIZED', 'missing or invalid API key')
    return
  }
  const origin = `${req.socket.encrypted ? 'https' : 'http'}://${req.headers.host}`
  if (req.method === 'GET' && path === '/sandboxes/search') {
    return send(res, 200, { sandboxes: [{ ...sandbox(origin), cursor: 'c1' }], next_cursor: null, total: 1, total_relation: 'eq' })
  }
  if (req.method === 'GET' && path === '/sandboxes') {
    return send(res, 200, { sandboxes: [{ ...sandbox(origin), cursor: 'c1' }], next_cursor: null })
  }
  if (req.method === 'POST' && path === '/build-contexts') {
    readBody(req, (body) => {
      let declared
      try {
        declared = JSON.parse(body.toString('utf8'))
      } catch {
        declared = undefined
      }
      if (!declared || typeof declared.dockerfile !== 'string' || !Number.isSafeInteger(declared.bytes) || declared.bytes <= 0 || !/^[0-9a-f]{64}$/.test(declared.sha256)) {
        return sendError(res, 400, 'BAD_REQUEST', 'malformed build context declaration')
      }
      const id = `bctx_${randomBytes(8).toString('hex')}`
      contexts.set(id, { declared })
      send(res, 201, {
        id, state: 'uploading', region_id: 'local', dockerfile: declared.dockerfile, bytes: declared.bytes, sha256: declared.sha256,
        parts: [{ part_number: 1, bytes: declared.bytes, url: `${origin}/storage/${id}` }],
      })
    })
    return
  }
  const complete = path.match(/^\/build-contexts\/([^/]+)\/complete$/)
  if (complete && req.method === 'POST') {
    req.resume()
    const id = decodeURIComponent(complete[1])
    const context = contexts.get(id)
    if (!context?.stored) return sendError(res, 400, 'BAD_REQUEST', 'nothing was uploaded')
    const { declared, stored } = context
    if (stored.length !== declared.bytes || createHash('sha256').update(stored).digest('hex') !== declared.sha256) {
      return sendError(res, 400, 'BAD_REQUEST', 'the upload does not match its declared size and sha256')
    }
    if (tarEntry(stored, '.daytona-context/1/hello.txt') !== HELLO) return sendError(res, 400, 'BAD_REQUEST', 'the build context has no .daytona-context/1/hello.txt with the expected content')
    return send(res, 200, { id, state: 'ready', region_id: 'local', dockerfile: declared.dockerfile, bytes: declared.bytes, sha256: declared.sha256, parts: [] })
  }
  if (req.method === 'POST' && path === '/images') {
    req.resume()
    return send(res, 202, { id: IMAGE_ID, status: 'pending' })
  }
  if (req.method === 'GET' && path === `/images/${IMAGE_ID}`) return send(res, 200, imageWire('dockerfile'))
  const one = path.match(/^\/sandboxes\/([^/]+)(\/access-token)?$/)
  if (one) {
    const id = decodeURIComponent(one[1])
    if (id !== SANDBOX_ID) return sendError(res, 404, 'NOT_FOUND', `sandbox ${id} not found`)
    if (req.method === 'GET' && !one[2]) return send(res, 200, sandbox(origin))
    if (req.method === 'POST' && one[2]) {
      req.resume()
      return send(res, 201, {
        access_token: SANDBOX_TOKEN,
        token_type: 'Bearer',
        expires_at: new Date(Date.now() + 3_600_000).toISOString(),
        operations: ['toolbox'],
        ports: null,
      })
    }
  }
  sendError(res, 404, 'NOT_FOUND', `the mock does not serve ${req.method} ${path}`)
}

const server = createServer(handle)
server.listen(PORT, '127.0.0.1', () => {
  console.log(`LISTENING ${server.address().port}`)
})

if (process.env.MOCK_TLS_CERT && process.env.MOCK_TLS_KEY) {
  const tlsServer = createTlsServer({ cert: readFileSync(process.env.MOCK_TLS_CERT), key: readFileSync(process.env.MOCK_TLS_KEY) }, handle)
  tlsServer.listen(0, '127.0.0.1', () => {
    console.log(`LISTENING_TLS ${tlsServer.address().port}`)
  })
}
