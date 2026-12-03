/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { HttpTransport } from './http.js'
import { BadRequestError } from './errors/DaytonaError.js'
import type { GitCommit, GitCommitResponse, GitConfigScope, GitRemote, GitStatus, ListResult } from './types.js'
import type * as toolbox from './gen/toolbox-types.js'
import { assertInternal } from './internal.js'
import type { Internal } from './internal.js'
import { assertKnownOptions, badRequest, optionKeys } from './options.js'
import { gitCommitFromWire, gitCommitResponseFromWire, gitRemoteFromWire, gitStatusFromWire, envelopeList, listItems, malformedResponse, record, strList } from './toolboxModels.js'
import { MAX_TIMER_DELAY_MS } from './options.js'
import { deepFrozen } from './frozen.js'
import { pathSequence } from './filesystemInputs.js'
import { abortAware, callSignal, throwIfAborted } from './abort.js'

export interface CloneOptions {
  /** Where to clone to, inside the sandbox. */
  readonly path: string
  readonly branch?: string
  readonly commitId?: string
  /** Shallow clone with this many commits. */
  readonly depth?: number
  readonly insecureSkipTls?: boolean
  /**
   * The SDK sends `username` and `password` as given, but the sandbox uses
   * them only as a pair: with just one of them the clone runs without
   * credentials.
   */
  readonly username?: string
  /** Used only together with `username`. */
  readonly password?: string
  /** Request budget in seconds; default 1800, `0` for no limit. */
  readonly timeoutSeconds?: number
  /**
   * Aborting it ends the call: the request is cancelled and the call rejects
   * with the cancellation error (`REQUEST_CANCELLED`, 499, with the signal's
   * reason as `cause`); an already aborted signal sends no request. A clone the sandbox already
   * started may still finish there.
   */
  readonly signal?: AbortSignal
}

export interface CommitOptions {
  readonly author: string
  readonly email: string
  readonly allowEmpty?: boolean
}

export interface InitOptions {
  readonly bare?: boolean
  readonly initialBranch?: string
}

export interface CredentialOptions {
  /**
   * The SDK sends `username` and `password` as given, but the sandbox uses
   * them only as a pair: with just one of them the operation runs without
   * credentials.
   */
  readonly username?: string
  /** Used only together with `username`. */
  readonly password?: string
  readonly branch?: string
  /** A remote configured in the repository (see `listRemotes()`), not a URL. */
  readonly remote?: string
  /** Request budget in seconds; default 1800, `0` for no limit. */
  readonly timeoutSeconds?: number
  /**
   * Aborting it ends the call: the request is cancelled and the call rejects
   * with the cancellation error (`REQUEST_CANCELLED`, 499, with the signal's
   * reason as `cause`); an already aborted signal sends no request. A pull or push the sandbox already
   * started may still finish there.
   */
  readonly signal?: AbortSignal
}

export interface PushOptions extends CredentialOptions {
  readonly setUpstream?: boolean
}

const GIT_REMOTE_TIMEOUT_SECONDS = 30 * 60

export interface GitConfigOptions {
  readonly path?: string
  /** Default `'global'`. */
  readonly scope?: GitConfigScope
}

export interface ResetOptions {
  /** One of `mixed` (Git's default), `soft`, `hard`, `merge` or `keep`. */
  readonly mode?: string
  readonly target?: string
  readonly files?: readonly string[]
}

/** Options of `git.deleteBranch()`. */
export interface DeleteBranchOptions {
  /**
   * Delete the branch even when it is not merged (`git branch -D`). Default
   * `false`: a safe deletion (`git branch -d`) that refuses an unmerged branch
   * with `ConflictError` (`CONFLICT`).
   */
  readonly force?: boolean
}

export interface RestoreOptions {
  readonly staged?: boolean
  readonly worktree?: boolean
  readonly source?: string
}

const CLONE_OPTION_KEYS = optionKeys<CloneOptions>()({
  path: true, branch: true, commitId: true, depth: true, insecureSkipTls: true, username: true, password: true, timeoutSeconds: true, signal: true,
})
const COMMIT_OPTION_KEYS = optionKeys<CommitOptions>()({ author: true, email: true, allowEmpty: true })
const INIT_OPTION_KEYS = optionKeys<InitOptions>()({ bare: true, initialBranch: true })
const CREDENTIAL_OPTION_KEYS = optionKeys<CredentialOptions>()({ username: true, password: true, branch: true, remote: true, timeoutSeconds: true, signal: true })
const PUSH_OPTION_KEYS = optionKeys<PushOptions>()({
  username: true, password: true, branch: true, remote: true, timeoutSeconds: true, setUpstream: true, signal: true,
})
const GIT_CONFIG_OPTION_KEYS = optionKeys<GitConfigOptions>()({ path: true, scope: true })
const RESET_OPTION_KEYS = optionKeys<ResetOptions>()({ mode: true, target: true, files: true })
const RESTORE_OPTION_KEYS = optionKeys<RestoreOptions>()({ staged: true, worktree: true, source: true })
const DELETE_BRANCH_OPTION_KEYS = optionKeys<DeleteBranchOptions>()({ force: true })

/** Sandbox git namespace (`sandbox.git`). */
export class GitService {
  private readonly transport: HttpTransport

  /** @internal */
  constructor(token: Internal, transport: HttpTransport)
  /** Built by the SDK: get it from `sandbox.git`. */
  constructor(token: Internal, ...init: never[])
  constructor(token: Internal, transport: HttpTransport) {
    assertInternal(token, 'GitService')
    this.transport = transport
  }

  /**
   * Clone a repository, optionally shallow and with per-call TLS relaxation.
   *
   * A timeout or an abort ends the SDK's wait, not the clone: a clone that
   * times out can keep running and leave `path` behind, and a retry into the
   * same path then fails because it is not empty. Clone into a new path, or
   * remove the old one first.
   */
  public async clone(url: string, options: CloneOptions): Promise<void> {
    assertKnownOptions('CloneOptions', options, CLONE_OPTION_KEYS)
    const depth = validateCloneDepth(options.depth)
    const insecureSkipTls = optionalBoolean(options.insecureSkipTls, 'insecureSkipTls')
    const body: toolbox.CloneRequest = {
      url,
      path: options.path,
      branch: options.branch,
      commit_id: options.commitId,
      depth,
      insecureSkipTls: insecureSkipTls === true ? true : undefined,
      username: options.username,
      password: options.password,
    }
    const signal = remoteSignal(options.signal, 'git clone')
    await this.transport.post<void>('/git/clone', body, timeoutConfig(options.timeoutSeconds, signal))
      .catch((error: unknown) => { throw abortAware(error, signal, 'git clone') })
  }

  public async init(path: string, options: InitOptions = {}): Promise<void> {
    assertKnownOptions('InitOptions', options, INIT_OPTION_KEYS)
    await this.transport.post<void>('/git/init', {
      path,
      bare: optionalBoolean(options.bare, 'bare') ?? false,
      initial_branch: options.initialBranch,
    })
  }

  public async status(path: string): Promise<GitStatus> {
    return gitStatusFromWire(await this.transport.get<toolbox.GitStatus>('/git/status', { params: { path } }))
  }

  /** Stage an array of string pathspecs (not a bare string). */
  public async add(path: string, files: readonly string[]): Promise<void> {
    const body: toolbox.AddRequest = { path, files: pathSequence('files', files) }
    await this.transport.post<void>('/git/add', body)
  }

  public async reset(path: string, options: ResetOptions = {}): Promise<void> {
    assertKnownOptions('ResetOptions', options, RESET_OPTION_KEYS)
    await this.transport.post<void>('/git/reset', {
      path,
      mode: options.mode,
      target: options.target,
      files: options.files === undefined ? undefined : pathSequence('files', options.files),
    })
  }

  public async restore(path: string, files: readonly string[], options: RestoreOptions = {}): Promise<void> {
    assertKnownOptions('RestoreOptions', options, RESTORE_OPTION_KEYS)
    await this.transport.post<void>('/git/restore', {
      path,
      files: pathSequence('files', files),
      staged: optionalBoolean(options.staged, 'staged'),
      worktree: optionalBoolean(options.worktree, 'worktree'),
      source: options.source,
    })
  }

  /** List the configured remotes; URLs come back with any credentials removed. */
  public async listRemotes(path: string): Promise<ListResult<GitRemote>> {
    const data = await this.transport.get<toolbox.ListRemotesResponse>('/git/remotes', { params: { path } })
    const d = 'git remotes response'
    const remotes = record(data, d).remotes
    if (Array.isArray(remotes)) {
      remotes.forEach((remote: unknown, index) => {
        if (typeof remote !== 'object' || remote === null || Array.isArray(remote)) throw malformedResponse(`${d}: remotes[${index}] must be an object`)
      })
    }
    return deepFrozen({ items: envelopeList(data, 'remotes', d, gitRemoteFromWire) })
  }

  public async addRemote(path: string, name: string, url: string): Promise<void> {
    await this.transport.post<void>('/git/remotes', { path, name, url })
  }

  /** Commit staged changes, optionally allowing an empty commit. */
  public async commit(path: string, message: string, options: CommitOptions): Promise<GitCommitResponse> {
    assertKnownOptions('CommitOptions', options, COMMIT_OPTION_KEYS)
    const author = options?.author?.trim() ?? ''
    const email = options?.email?.trim() ?? ''
    if (!author || !email) throw new BadRequestError('git.commit requires author and email', { statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
    const body: toolbox.CommitRequest = {
      path,
      message,
      author,
      email,
      allow_empty: optionalBoolean(options.allowEmpty, 'allowEmpty') === true ? true : undefined,
    }
    return gitCommitResponseFromWire(await this.transport.post<toolbox.CommitResponse>('/git/commit', body))
  }

  /**
   * Pull from the configured or named remote.
   *
   * Fast-forward only: when the histories have diverged it fails instead of
   * merging. With neither `branch` nor `remote` it pulls the checked-out
   * branch's configured upstream; otherwise it pulls the checked-out branch
   * from `remote` (default `origin`), and `branch`, when given, must name the
   * checked-out branch (else `BadRequestError`). A timeout or an abort ends
   * the SDK's wait, not the pull in the sandbox.
   */
  public async pull(path: string, options: CredentialOptions = {}): Promise<void> {
    assertKnownOptions('CredentialOptions', options, CREDENTIAL_OPTION_KEYS)
    const body: toolbox.RepoRequest = {
      path,
      username: options.username,
      password: options.password,
      branch: options.branch,
      remote: options.remote,
    }
    const signal = remoteSignal(options.signal, 'git pull')
    await this.transport.post<void>('/git/pull', body, timeoutConfig(options.timeoutSeconds, signal))
      .catch((error: unknown) => { throw abortAware(error, signal, 'git pull') })
  }

  /**
   * Push to the configured or named remote: `branch` (default: the
   * checked-out branch) goes to `remote` (default `origin`). A timeout or an
   * abort ends the SDK's wait, not the push in the sandbox.
   */
  public async push(path: string, options: PushOptions = {}): Promise<void> {
    assertKnownOptions('PushOptions', options, PUSH_OPTION_KEYS)
    const body: toolbox.RepoRequest = {
      path,
      username: options.username,
      password: options.password,
      branch: options.branch,
      remote: options.remote,
      setUpstream: optionalBoolean(options.setUpstream, 'setUpstream') === true ? true : undefined,
    }
    const signal = remoteSignal(options.signal, 'git push')
    await this.transport.post<void>('/git/push', body, timeoutConfig(options.timeoutSeconds, signal))
      .catch((error: unknown) => { throw abortAware(error, signal, 'git push') })
  }

  /** The config value, or undefined when the key is not set. */
  public async getConfig(key: string, options: GitConfigOptions = {}): Promise<string | undefined> {
    assertKnownOptions('GitConfigOptions', options, GIT_CONFIG_OPTION_KEYS)
    const data = await this.transport.get<unknown>('/git/config', {
      params: { key, path: options.path, scope: configScope(options.scope) },
    })
    const value = record(data, 'git config response').value
    if (value === undefined || value === null) return undefined
    if (typeof value !== 'string') throw malformedResponse('git config response: value must be a string or null')
    return value
  }

  /**
   * Set a git config value. A sandbox access token needs `toolbox:exec` as
   * well as `toolbox:git` for this (`toolbox` covers both): without
   * `toolbox:exec` it throws `ForbiddenError` (403), while {@link getConfig}
   * still works.
   */
  public async setConfig(key: string, value: string, options: GitConfigOptions = {}): Promise<void> {
    assertKnownOptions('GitConfigOptions', options, GIT_CONFIG_OPTION_KEYS)
    await this.transport.post<void>('/git/config', {
      key,
      value,
      path: options.path,
      scope: configScope(options.scope),
    })
  }

  /** List branch names: one page of `{ items }`. */
  public async listBranches(path: string): Promise<ListResult<string>> {
    const data = await this.transport.get<toolbox.BranchList>('/git/branches', { params: { path } })
    return deepFrozen({ items: strList(record(data, 'git branches response'), 'branches', 'git branches response') })
  }

  public async createBranch(path: string, name: string): Promise<void> {
    const body: toolbox.BranchRequest = { path, name }
    await this.transport.post<void>('/git/branches', body)
  }

  /**
   * Delete a branch. The default is a safe deletion (`git branch -d`): a branch
   * that is not merged throws `ConflictError` (`CONFLICT`); `{ force: true }`
   * deletes it anyway (`git branch -D`). The checked-out branch is never
   * deleted, even with `force` (`ConflictError`); a branch that does not exist
   * throws `GitBranchNotFoundError`.
   */
  public async deleteBranch(path: string, name: string, options: DeleteBranchOptions = {}): Promise<void> {
    assertKnownOptions('DeleteBranchOptions', options, DELETE_BRANCH_OPTION_KEYS)
    const force = optionalBoolean(options.force, 'force')
    const body: toolbox.BranchRequest & { force?: true } = { path, name }
    if (force === true) body.force = true
    await this.transport.delete<void>('/git/branches', { data: body })
  }

  public async checkoutBranch(path: string, branch: string): Promise<void> {
    const body: toolbox.CheckoutRequest = { path, branch }
    await this.transport.post<void>('/git/checkout', body)
  }

  /** List commits, newest first: the whole log in one page, with no paging. */
  public async history(path: string): Promise<ListResult<GitCommit>> {
    const data = await this.transport.get<toolbox.CommitInfo[] | ListResult<toolbox.CommitInfo>>('/git/history', { params: { path } })
    return listItems(data, 'items', 'git history response', gitCommitFromWire)
  }
}

/** A boolean option, never truth-tested: `'false'` is refused, not read as true. */
function optionalBoolean(value: boolean | undefined, name: string): boolean | undefined {
  if (value !== undefined && typeof value !== 'boolean') throw badRequest(`${name} must be a boolean`)
  return value
}

function configScope(scope: GitConfigScope | undefined): GitConfigScope {
  if (scope === undefined) return 'global'
  if (scope !== 'global' && scope !== 'local') {
    throw new BadRequestError("scope must be 'global' or 'local'", { statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
  }
  return scope
}

function validateCloneDepth(depth: number | undefined): number | undefined {
  if (depth === undefined) return undefined
  if (!Number.isInteger(depth) || depth <= 0) {
    throw new BadRequestError('depth must be a positive integer', { statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
  }
  return depth
}

/** A remote call's `signal`, checked; an already aborted one throws before any request. */
function remoteSignal(signal: unknown, what: string): AbortSignal | undefined {
  const checked = callSignal(signal)
  throwIfAborted(checked, what)
  return checked
}

/** The request budget of a remote git operation, in axios milliseconds, with the caller's signal. */
function timeoutConfig(timeoutSeconds: number | undefined, signal: AbortSignal | undefined): { readonly timeout: number; readonly signal?: AbortSignal } {
  if (timeoutSeconds === undefined) return { timeout: GIT_REMOTE_TIMEOUT_SECONDS * 1000, signal }
  if (typeof timeoutSeconds !== 'number' || !Number.isFinite(timeoutSeconds) || timeoutSeconds < 0) {
    throw new BadRequestError('timeoutSeconds must be a non-negative finite number of seconds', { statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
  }
  // The toolbox takes no timeout on these routes, so the deadline is the
  // SDK's own: 0, or a value above the longest timer, is no limit, as for
  // every 2.x timeout.
  const timeoutMs = Math.ceil(timeoutSeconds * 1000)
  return { timeout: timeoutMs > MAX_TIMER_DELAY_MS ? 0 : timeoutMs, signal }
}
