/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import axios from 'axios'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import ts from 'typescript'
import { PortsService } from '../src/v2/Ports.js'
import { INTERNAL } from '../src/v2/internal'

it('runs the README preview example: a public expose, then a separate signed link', async () => {
  // Given the README block that chooses between a public URL and a signed link.
  const root = join(__dirname, '..')
  const source = [...readFileSync(join(root, 'README.md'), 'utf8').matchAll(/```ts\n([\s\S]*?)```/g)]
    .map((match) => match[1])
    .find((block) => block.includes('ports.expose(8080, { public: true })'))
  if (source === undefined) throw new Error('README has no preview helper example')
  const config = ts.readConfigFile(join(root, 'tsconfig.json'), ts.sys.readFile)
  const parsed = ts.parseJsonConfigFileContent(config.config, ts.sys, root)
  const fixture = join(root, 'README.preview.ts')
  const host = ts.createCompilerHost(parsed.options)
  const getSourceFile = host.getSourceFile.bind(host)
  const typed = `import type { Sandbox } from '@daytona/sdk/v2'\ndeclare const sandbox: Sandbox\nexport {}\n${source}`
  host.getSourceFile = (path, languageVersion) => path === fixture
    ? ts.createSourceFile(path, typed, languageVersion, true)
    : getSourceFile(path, languageVersion)
  const program = ts.createProgram([fixture], { ...parsed.options, noEmit: true }, host)
  expect(ts.getPreEmitDiagnostics(program).map((diagnostic) => ts.flattenDiagnosticMessageText(diagnostic.messageText, '\n'))).toEqual([])
  const requests: { readonly method?: string; readonly path?: string; readonly body: unknown }[] = []
  const http = axios.create({ adapter: async (request) => {
    requests.push({ method: request.method, path: request.url, body: JSON.parse(request.data) })
    const data = request.url?.endsWith('/signed-preview-urls')
      ? { url: 'https://8080-signed.preview.invalid', token: 'signed', expires_at: '2026-01-01T01:00:00Z' }
      : { port: 8080, public: true, url: 'https://8080-sbx.preview.invalid', created_at: '2026-01-01T00:00:00Z' }
    return { config: request, status: 200, statusText: 'OK', headers: {}, data }
  } })
  const sandbox = { ports: new PortsService(INTERNAL, undefined, http, 'sbx') }
  const output: unknown[][] = []

  // When running the exact README block.
  const compiled = ts.transpileModule(source, { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2021 } })
  const run = new Function('sandbox', 'console', `return (async () => {\n${compiled.outputText}\n})()`)
  await run(sandbox, { log: (...values: unknown[]) => output.push(values) })

  // Then the public URL comes from a public expose, and the signed link is a
  // separate request with the README's lifetime.
  expect(requests).toEqual([
    { method: 'put', path: '/sandboxes/sbx/ports/8080', body: { public: true } },
    { method: 'post', path: '/sandboxes/sbx/ports/8080/signed-preview-urls', body: { expires_in_seconds: 3600 } },
  ])
  expect(output).toEqual([['https://8080-sbx.preview.invalid'], ['https://8080-signed.preview.invalid']])
}, 30_000)
