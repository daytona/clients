/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// One run of dotenv-endpoint.mjs: builds the namespace client named by argv[2]
// (`v2` or `v0`), with the API key in code when argv[3] is `code` (else from
// DAYTONA_API_KEY), sends one request (v2 lists sandboxes, v0 gets one) and
// prints what happened as JSON.

import { Daytona } from '@daytona/sdk'

const [namespace, keySource] = process.argv.slice(2)
const root = new Daytona(keySource === 'code' ? { apiKey: 'dotenv-code-key', requestTimeoutSeconds: 10 } : { requestTimeoutSeconds: 10 })
let outcome
try {
  if (namespace === 'v0') await root.v0.get('dotenv-endpoint-check')
  else await root.v2.list()
  outcome = { result: 'answered' }
} catch (error) {
  outcome = {
    result: 'error',
    name: error?.name,
    code: error?.code,
    source: error?.source,
    message: String(error?.message ?? error),
  }
}
await root.close().catch(() => undefined)
console.log(JSON.stringify(outcome))
