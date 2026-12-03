/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

const CREDENTIAL_NAME =
  /(?:^|[^A-Za-z0-9])(?:KEY|SECRET|TOKEN|PASSWORD|PASSWD|PASSPHRASE|PASS|PWD|CREDENTIALS?|AUTH|AUTHORIZATION|COOKIE)(?:$|[^A-Za-z0-9])|(?:APIKEY|ACCESSKEY|SECRETKEY|PRIVATEKEY|SIGNINGKEY|ENCRYPTIONKEY|MASTERKEY|SSHKEY|PASSWORD|PASSWD|PASSPHRASE|SECRET|TOKEN|CREDENTIALS?|AUTH|AUTHORIZATION)$/i
const METADATA_NAME =
  /[^A-Za-z0-9](?:ID|NAME|TYPE|METHOD|SCHEME|TTL|PATH|FILE|FILENAME|DIR|DIRECTORY|URL|URI|ENDPOINT|HOST|DOMAIN|PORT|COUNT|LENGTH|SIZE|LIMIT|ENABLED|DISABLED|REQUIRED|PRESENT|EXISTS|FORMAT|ALGORITHM|VERSION|EXPIRY|EXPIRES|DURATION|TIMEOUT|PREFIX|SUFFIX|REF|REFERENCE|ARN|POLICY|SECURE|HTTPONLY|SAMESITE)$/i
const PUBLIC_KEY_NAME = /(?:PUBLIC|PUBLISHABLE)[^A-Za-z0-9]*KEY$/i
const TOKEN_VALUE =
  /^(?:sk-|gh[pousr]_|github_pat_|glpat-|npm_|[sr]k_(?:live|test)_|xox[bpars]-|xapp-|AIza|ya29\.)[A-Za-z0-9_.-]{20,}$/
const AWS_KEY_VALUE = /^(?:AKIA|ASIA)[A-Z0-9]{16}$/
const DAYTONA_KEY_VALUE = /^(?:(?:dtn|dtno|dtnv)_(?:[a-f0-9]{32}|[a-f0-9]{64})|dtni_[A-Za-z0-9_-]{43})$/
const JWT_VALUE = /^eyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}$/
const PRIVATE_KEY_FRAMES = [
  'PRIVATE KEY',
  'RSA PRIVATE KEY',
  'EC PRIVATE KEY',
  'DSA PRIVATE KEY',
  'OPENSSH PRIVATE KEY',
  'ENCRYPTED PRIVATE KEY',
  'PGP PRIVATE KEY BLOCK',
].map((label) => [`-----BEGIN ${label}-----`, `-----END ${label}-----`] as const)
const NONBLANK = /\S/
const URL_SCHEME = /^[A-Za-z][A-Za-z0-9+.-]*:\/\//
const SIGNATURE_NAME = /(?:^|[^A-Za-z0-9])(?:SIG|SIGNATURE)(?:$|[^A-Za-z0-9])/i
const DUMMY_VALUES: Readonly<Record<string, true>> = {
  test: true,
  dummy: true,
  placeholder: true,
  'your-api-key': true,
  your_api_key: true,
  changeme: true,
}
const MESSAGE =
  'A sandbox environment variable may contain a raw API key, token, password, or other secret. Raw environment values are readable by sandbox code and may be persisted. Prefer a Daytona Secret with an allowed host for supported HTTPS-header authentication; otherwise keep credentials outside the sandbox or use short-lived, scoped credentials. https://www.daytona.io/docs/en/secrets/'

/** Warn once for this operation without retaining or disclosing any environment entries. */
export function warnIfRawCredentials(env: unknown): void {
  if (typeof env !== 'object' || env === null) return
  for (const name in env) {
    if (!Object.prototype.hasOwnProperty.call(env, name)) continue
    const raw: unknown = Reflect.get(env, name)
    if (typeof raw !== 'string') continue
    const value = raw.trim()
    if (isExempt(value)) continue
    const scheme = URL_SCHEME.exec(value)
    if (
      isRecognizable(value) ||
      (scheme !== null ? hasUrlCredentials(value, scheme[0].length) : !isObviousPath(value) && isCredentialName(name))
    ) {
      console.warn(MESSAGE)
      return
    }
  }
}

function isExempt(value: string): boolean {
  return (
    value === '' ||
    value.startsWith('dtn_secret_') ||
    value.startsWith('dtns_') ||
    value.startsWith('rlps_') ||
    (value.length <= 'your-api-key'.length && DUMMY_VALUES[value.toLowerCase()] === true)
  )
}

function isCredentialName(name: string): boolean {
  return !METADATA_NAME.test(name) && !PUBLIC_KEY_NAME.test(name) && CREDENTIAL_NAME.test(name)
}

function isRecognizable(value: string): boolean {
  if (
    (value.startsWith('sk-ant-') && value.length > 'sk-ant-'.length) ||
    (value.startsWith('sk-or-v1-') && value.length > 'sk-or-v1-'.length) ||
    TOKEN_VALUE.test(value) ||
    AWS_KEY_VALUE.test(value) ||
    DAYTONA_KEY_VALUE.test(value) ||
    JWT_VALUE.test(value)
  )
    return true
  const firstFrame = value.indexOf('-----BEGIN ')
  if (firstFrame === -1) return false
  for (const [begin, end] of PRIVATE_KEY_FRAMES) {
    let start = firstFrame
    while (start < value.length) {
      const frame = value.indexOf(begin, start)
      if (frame === -1) break
      const bodyStart = frame + begin.length
      const bodyEnd = value.indexOf(end, bodyStart)
      if (bodyEnd === -1) break
      for (let index = bodyStart; index < bodyEnd; index++) {
        if (NONBLANK.test(value.charAt(index))) return true
      }
      start = bodyEnd + end.length
    }
  }
  return false
}

function hasUrlCredentials(value: string, authorityStart: number): boolean {
  let authorityEnd = authorityStart
  while (
    authorityEnd < value.length &&
    value[authorityEnd] !== '/' &&
    value[authorityEnd] !== '?' &&
    value[authorityEnd] !== '#'
  )
    authorityEnd++
  const at = value.lastIndexOf('@', authorityEnd - 1)
  if (at >= authorityStart) {
    const colon = value.indexOf(':', authorityStart)
    const candidateStart = colon >= authorityStart && colon < at ? colon + 1 : authorityStart
    if (!isExempt(value.slice(candidateStart, at))) return true
  }
  const fragment = value.indexOf('#', authorityEnd)
  const query = value.indexOf('?', authorityEnd)
  if (query === -1 || (fragment !== -1 && query > fragment)) return false
  const queryEnd = fragment === -1 ? value.length : fragment
  for (let start = query + 1; start < queryEnd;) {
    const ampersand = value.indexOf('&', start)
    const end = ampersand === -1 || ampersand > queryEnd ? queryEnd : ampersand
    const equals = value.indexOf('=', start)
    if (equals !== -1 && equals < end) {
      const candidate = value.slice(equals + 1, end)
      if (!isExempt(candidate)) {
        if (isRecognizable(candidate)) return true
        const name = value.slice(start, equals)
        if (isCredentialName(name) || SIGNATURE_NAME.test(name)) return true
      }
    }
    start = end + 1
  }
  return false
}

function isObviousPath(value: string): boolean {
  return (
    value.startsWith('/') ||
    value.startsWith('./') ||
    value.startsWith('../') ||
    value.startsWith('~/') ||
    value.startsWith('\\') ||
    value.startsWith('.\\') ||
    value.startsWith('..\\') ||
    value.startsWith('~\\') ||
    /^[A-Za-z]:[/\\]/.test(value)
  )
}
