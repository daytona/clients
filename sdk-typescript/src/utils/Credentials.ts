/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import type { DaytonaEnvReader } from './Runtime'

/** The credential a client authenticates with. At most one of `apiKey` / `jwtToken` is set. */
export interface ResolvedCredentials {
  apiKey?: string
  jwtToken?: string
  organizationId?: string
}

/**
 * Resolves the credential as one unit from the first source that supplies one.
 *
 * Sources, in order: the given values (`DaytonaConfig`), the process environment, then
 * `.env.local` / `.env`. A source supplies a credential when it sets an API key or a JWT;
 * within that source the API key is preferred. The dotenv files are consulted only when
 * neither of the first two supplies a credential, so a file never replaces a credential set
 * by the caller, and the two credential variables are never taken from different sources.
 *
 * The organization ID comes from the given values, then the process environment, and from
 * the files only when the credential came from the files too.
 *
 * @param given - Values passed in code.
 * @param reader - Reader for the process environment and dotenv files; `null` restricts
 * resolution to the given values.
 */
export function resolveCredentials(
  given: ResolvedCredentials,
  reader: Pick<DaytonaEnvReader, 'getFromProcessEnv' | 'getFromFile'> | null,
): ResolvedCredentials {
  let { apiKey, jwtToken, organizationId } = given
  let fromFiles = false
  if (!apiKey && !jwtToken && reader) {
    apiKey = reader.getFromProcessEnv('DAYTONA_API_KEY')
    jwtToken = reader.getFromProcessEnv('DAYTONA_JWT_TOKEN')
    if (!apiKey && !jwtToken) {
      apiKey = reader.getFromFile('DAYTONA_API_KEY')
      jwtToken = reader.getFromFile('DAYTONA_JWT_TOKEN')
      fromFiles = true
    }
  }

  if (!organizationId && reader) {
    organizationId =
      reader.getFromProcessEnv('DAYTONA_ORGANIZATION_ID') ||
      (fromFiles ? reader.getFromFile('DAYTONA_ORGANIZATION_ID') : undefined)
  }

  return {
    apiKey: apiKey || undefined,
    jwtToken: apiKey ? undefined : jwtToken || undefined,
    organizationId: organizationId || undefined,
  }
}
