/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

export type RuntimeCheckResult = {
  listOk: boolean
  notFoundOk: boolean
  toolboxListOk: boolean
  toolboxWatchOk: boolean
  bulkReadOk: boolean
  capOk: boolean
  /** Set only when `localFiles` was passed. */
  imageBuildOk?: boolean
  /** Set only when `localFiles.v0` was passed and the package carries the v0 bundle. */
  v0ImageOk?: boolean
  /** `bundled`, `unbundled`, or what went wrong. */
  v0: string
  [detail: string]: unknown
}

/**
 * The parts of the `@daytona/sdk` module the checks use. Structural, so both
 * the ES module and the CommonJS declarations satisfy it.
 */
export type SdkModule = {
  readonly Daytona: new (config: { readonly apiKey?: string; readonly maxResponseBytes?: number; readonly requestTimeoutSeconds?: number }) => {
    readonly v2: { list(): Promise<{ readonly items: readonly object[] }>; get(id: string): Promise<object>; readonly images: { build(builder: never): Promise<object> } }
    readonly v0: object
    close(): Promise<void>
  }
  readonly DaytonaNotFoundError: abstract new (...args: never[]) => Error
}

/** The local-file image build's inputs (Node.js runtimes only). */
export type LocalFilesOptions = {
  /** `ImageBuilder` from `@daytona/sdk/v2`, as the runtime loaded it. */
  readonly ImageBuilder: { fromDockerfile(dockerfile: string): { addLocalDir(localPath: string, remotePath: string): object } }
  /** The runtime's `@daytona/sdk/v0` module; its `Image` is used only when the package carries the v0 bundle. */
  readonly v0?: object
  /** An absolute directory holding `hello.txt` and a `Dockerfile` (lib.sh `make_context_dir`). */
  readonly contextDir: string
}

export declare function runChecks(sdk: SdkModule, options: { readonly apiKey: string | undefined; readonly localFiles?: LocalFilesOptions }): Promise<RuntimeCheckResult>
