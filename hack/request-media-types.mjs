// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0
//
// Finds operations in an OpenAPI spec that take a request body but declare no
// request media type. Used by hack/check-request-media-types.mjs.
//
// Local `$ref`s (path items, parameters, request bodies) are resolved before
// checking. A `$ref` that cannot be resolved is reported, so nothing is skipped.

const METHODS = ['get', 'put', 'post', 'delete', 'options', 'head', 'patch', 'trace']

/**
 * Splits a local `$ref` (a URI fragment, RFC 6901 section 6) into reference tokens: percent-decode the whole
 * fragment into the JSON Pointer string, split it on '/', then unescape each token ('~1' before '~0').
 */
export function pointerTokens(ref) {
  const pointer = decodeURIComponent(ref.slice(1))
  if (pointer === '') return []
  if (!pointer.startsWith('/')) throw new Error(`invalid $ref ${ref}`)
  return pointer
    .slice(1)
    .split('/')
    .map((token) => token.replace(/~1/g, '/').replace(/~0/g, '~'))
}

/** Follows local `$ref` chains (`#/...`) to the referenced object. Throws on external, dangling or cyclic refs. */
function deref(spec, value) {
  const seen = new Set()
  let current = value
  while (current && typeof current === 'object' && typeof current.$ref === 'string') {
    const ref = current.$ref
    if (!ref.startsWith('#')) throw new Error(`unsupported $ref ${ref}`)
    if (seen.has(ref)) throw new Error(`cyclic $ref ${ref}`)
    seen.add(ref)
    current = pointerTokens(ref).reduce(
      (node, token) => (node && typeof node === 'object' && Object.hasOwn(node, token) ? node[token] : undefined),
      spec,
    )
    if (current === undefined) throw new Error(`unresolved $ref ${ref}`)
  }
  return current
}

export function checkSpec(spec, label) {
  const problems = []
  const swagger2 = typeof spec.swagger === 'string'
  const resolve = (value, where) => {
    try {
      return deref(spec, value)
    } catch (err) {
      problems.push(`${where}: ${err.message}`)
      return undefined
    }
  }

  for (const [path, rawItem] of Object.entries(spec.paths ?? {})) {
    const item = resolve(rawItem, `${label}: ${path}`)
    if (!item) continue
    for (const method of METHODS) {
      const op = item[method]
      if (!op) continue
      const where = `${label}: ${method.toUpperCase()} ${path}`
      if (swagger2) {
        const params = [...(item.parameters ?? []), ...(op.parameters ?? [])].map((p) => resolve(p, where))
        const hasBody = params.some((p) => p?.in === 'body' || p?.in === 'formData')
        const consumes = op.consumes ?? spec.consumes ?? []
        if (hasBody && consumes.length === 0) problems.push(`${where} has a request body but no "consumes"`)
      } else if (op.requestBody) {
        const body = resolve(op.requestBody, where)
        if (body && Object.keys(body.content ?? {}).length === 0) {
          problems.push(`${where} has a requestBody without "content"`)
        }
      }
    }
  }
  return problems
}
