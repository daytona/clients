/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// An endpoint variable that the runtime loaded from a working-directory
// dotenv file is refused before any request; one exported in the environment
// with no such file is used.
//   node dotenv-endpoint.mjs <loader>
// Run from a runtime directory that installed the packed SDK (its run.sh).
// <loader> is how the file reaches the environment:
//   bun                  Bun's default loading of the working directory's .env
//   node-env-file        node --env-file=.env
//   node-dotenv-preload  node -r dotenv/config (needs dotenv installed)
// For each of DAYTONA_V2_API_URL (daytona.v2) and DAYTONA_V0_API_URL
// (daytona.v0), with the API key from the environment and set in code, a
// local listener must see no request and the client must throw the SDK's
// BadRequestError naming the variable. Then the same variable exported with
// no dotenv file must reach the listener with the key (daytona.v0 only when
// the package carries the v0 bundle).

import { spawn } from 'node:child_process'
import { copyFileSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { once } from 'node:events'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const loader = process.argv[2]
const LOADERS = {
  bun: (child) => ['bun', [child]],
  'node-env-file': (child) => [process.execPath, ['--env-file=.env', child]],
  'node-dotenv-preload': (child) => [process.execPath, ['-r', 'dotenv/config', child]],
}
if (!(loader in LOADERS)) {
  console.error(`FAIL: unknown loader ${loader}; one of ${Object.keys(LOADERS).join(', ')}`)
  process.exit(1)
}

// The child imports the SDK installed in this runtime directory.
const child = join(process.cwd(), 'dotenv-endpoint-child.mjs')
copyFileSync(join(dirname(fileURLToPath(import.meta.url)), 'dotenv-endpoint-child.mjs'), child)
const bundled = process.env.RUNTIME_TEST_EXPECT_V0 !== 'unbundled'

const seen = []
const server = createServer((request, response) => {
  seen.push({ method: request.method, url: request.url, authorization: request.headers.authorization })
  response.writeHead(401, { 'content-type': 'application/json' }).end('{"message":"refused","statusCode":401}')
})
server.listen(0, '127.0.0.1')
await once(server, 'listening')
const listener = `http://127.0.0.1:${server.address().port}`

const VARS = { v2: 'DAYTONA_V2_API_URL', v0: 'DAYTONA_V0_API_URL' }
const KEYS = { env: 'dotenv-env-key', code: 'dotenv-code-key' }

async function run(namespace, keySource, { dotenv, exported }) {
  const dir = mkdtempSync(join(tmpdir(), 'daytona-dotenv-runtime-'))
  try {
    // `node --env-file` refuses to start without the file, so every run has one.
    writeFileSync(join(dir, '.env'), dotenv ? `${VARS[namespace]}=${listener}\n` : 'UNRELATED=1\n')
    const env = { ...process.env }
    for (const name of ['DAYTONA_API_KEY', 'DAYTONA_JWT_TOKEN', 'DAYTONA_PROJECT_ID', 'DAYTONA_V2_API_URL', 'DAYTONA_V0_API_URL', 'DAYTONA_API_URL', 'DOTENV_CONFIG_PATH', 'NODE_OPTIONS']) delete env[name]
    // As a shell that starts the program in `dir` sets it.
    env.PWD = dir
    if (keySource === 'env') env.DAYTONA_API_KEY = KEYS.env
    if (exported) env[VARS[namespace]] = listener
    // Node resolves `-r dotenv/config` from the working directory.
    env.NODE_PATH = join(process.cwd(), 'node_modules')
    const [command, args] = LOADERS[loader](child)
    const proc = spawn(command, [...args, namespace, keySource], { cwd: dir, env })
    let stdout = ''
    let stderr = ''
    proc.stdout.on('data', (chunk) => (stdout += chunk))
    proc.stderr.on('data', (chunk) => (stderr += chunk))
    const [status] = await once(proc, 'close')
    const line = stdout.trim().split('\n').pop() ?? ''
    try {
      return JSON.parse(line)
    } catch {
      return { result: 'crashed', status, stdout, stderr }
    }
  } finally {
    rmSync(dir, { recursive: true, force: true })
  }
}

const failures = []
let cases = 0
for (const namespace of ['v2', 'v0']) {
  for (const keySource of ['env', 'code']) {
    cases++
    const label = `${loader} ${VARS[namespace]} in .env, key from ${keySource}`
    seen.length = 0
    const outcome = await run(namespace, keySource, { dotenv: true, exported: false })
    if (seen.length > 0) failures.push(`${label}: the listener got ${JSON.stringify(seen)}`)
    if (outcome.result !== 'error' || outcome.code !== 'BAD_REQUEST' || outcome.source !== 'SDK' || !outcome.message.includes(VARS[namespace]) || !outcome.message.includes('no request was sent')) {
      failures.push(`${label}: expected the SDK's BAD_REQUEST naming ${VARS[namespace]}, got ${JSON.stringify(outcome)}`)
    }

    if (namespace === 'v0' && !bundled) continue
    cases++
    const exportedLabel = `${loader} ${VARS[namespace]} exported with no dotenv file, key from ${keySource}`
    seen.length = 0
    const exported = await run(namespace, keySource, { dotenv: false, exported: true })
    if (!seen.some((request) => request.authorization === `Bearer ${KEYS[keySource]}`)) {
      failures.push(`${exportedLabel}: the listener did not get the key (${JSON.stringify(seen)}; ${JSON.stringify(exported)})`)
    }
  }
}
server.close()
rmSync(child, { force: true })
if (failures.length > 0) {
  for (const failure of failures) console.error(`FAIL: ${failure}`)
  process.exit(1)
}
console.log(`dotenv endpoint: ${cases} cases ok (${loader})`)
