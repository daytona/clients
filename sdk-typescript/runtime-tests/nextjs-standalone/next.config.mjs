/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// webpack build with standalone output: the server runs from
// .next/standalone, which holds only the files Next.js traced, so anything
// the SDK loads at run time that tracing misses is absent there.
export default {
  output: 'standalone',
}
