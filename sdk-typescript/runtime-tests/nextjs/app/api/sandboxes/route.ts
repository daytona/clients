/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import * as sdk from '@daytona/sdk'
import * as v0 from '@daytona/sdk/v0'
import { ImageBuilder } from '@daytona/sdk/v2'
import { runChecks } from '../../../runtime-checks.mjs'

export const dynamic = 'force-dynamic'

export async function GET(): Promise<Response> {
  const contextDir = process.env.RUNTIME_TEST_CONTEXT_DIR
  return Response.json(await runChecks(sdk, {
    apiKey: process.env.DAYTONA_API_KEY,
    localFiles: contextDir === undefined ? undefined : { ImageBuilder, v0, contextDir },
  }))
}
