# Daytona TypeScript SDK

The official TypeScript SDK for [Daytona](https://daytona.io), a secure and elastic infrastructure for running AI-generated code. Daytona provides full composable computers — [sandboxes](https://www.daytona.io/docs/en/sandboxes/) — that you can manage programmatically using the Daytona SDK.

The SDK provides an interface for sandbox management, file system operations, Git operations, language server protocol support, process and code execution, and computer use. For more information, see the [documentation](https://www.daytona.io/docs/en/typescript-sdk/).

## Installation

Install the package using **npm**:

```bash
npm install @daytona/sdk@0
```

or using **yarn**:

```bash
yarn add @daytona/sdk@0
```

The `@0` keeps you on the 0.x line: `@daytona/sdk` 2.x is a new major version with breaking changes.

## Get API key

Generate an API key from the [Daytona Dashboard ↗](https://app.daytona.io/dashboard/keys) to authenticate SDK requests and access Daytona services. For more information, see the [API keys](https://www.daytona.io/docs/en/api-keys/) documentation.

## Configuration

Configure the SDK using [environment variables](https://www.daytona.io/docs/en/configuration/#environment-variables) or by passing a [configuration object](https://www.daytona.io/docs/en/configuration/#configuration-in-code):

- `DAYTONA_API_KEY`: Your Daytona [API key](https://www.daytona.io/docs/en/api-keys/)
- `DAYTONA_API_URL`: The Daytona [API URL](https://www.daytona.io/docs/en/tools/api/)
- `DAYTONA_TARGET`: Default [region](https://www.daytona.io/docs/en/regions/) for sandboxes and snapshots (e.g. `us`, `eu`); a per-call `target` / `regionId` overrides it

```typescript
import { Daytona } from '@daytona/sdk'

// Initialize with environment variables
const daytona = new Daytona();

// Initialize with configuration object
const daytona = new Daytona({
  apiKey: 'YOUR_API_KEY',
  apiUrl: 'YOUR_API_URL',
  target: 'us',
});
```

### Customer-owned build-context storage

Local `Image` contexts use region-aware API upload access by default for both
`daytona.snapshot.create` and `daytona.create`. Set `target` (or `DAYTONA_TARGET`)
to your custom Daytona region ID. Snapshot `regionId` overrides that target. The
SDK uses the same captured region for upload access and creation.

Without an SDK target, creation still uses the organization's server-side default,
but upload access is unqualified. Explicitly configure the custom target for BYOC;
the SDK does not discover the organization's default region. The
[build-context storage guide](../BUILD_CONTEXT_STORAGE.md) covers the required
server deployment, IAM/runner setup, release order, and failure behavior.

For advanced integrations only, `getBuildContextUploadAccess` replaces API-issued
access for local contexts. No callback is needed on the managed path:

```typescript
const target = 'YOUR_CUSTOM_REGION_ID'
const daytona = new Daytona({
  apiKey: 'YOUR_DAYTONA_API_KEY',
  target,
  getBuildContextUploadAccess: async (regionId) => {
    if (regionId !== target) throw new Error('Unexpected build region')
    return {
      storageUrl: 'https://s3.us-east-1.amazonaws.com',
      bucket: 'your-build-context-bucket',
      region: 'us-east-1',
      organizationId: 'YOUR_ORGANIZATION_ID',
      accessKey: process.env.AWS_ACCESS_KEY_ID!,
      secret: process.env.AWS_SECRET_ACCESS_KEY!,
      sessionToken: process.env.AWS_SESSION_TOKEN || '',
    }
  },
})
```

The override requires a nonblank target and bucket, and must return access to the
organization prefix read by that region's runners. Override failures never fall
back to API-issued access.

## Create a sandbox

Create a sandbox to run your code securely in an isolated environment.

```typescript
import { Daytona } from '@daytona/sdk'

const daytona = new Daytona({apiKey: "YOUR_API_KEY"});
const sandbox = await daytona.create({
  language: 'typescript'
});
const response = await sandbox.process.codeRun('console.log("Hello World!")');
console.log(response.result);

// delete() returns once the deletion request is accepted; pass wait = true to return once the sandbox is destroyed
await sandbox.delete(60, true);
```

## Examples and guides

Daytona provides [examples](https://www.daytona.io/docs/en/getting-started/#examples) and [guides](https://www.daytona.io/docs/en/guides/) for common sandbox operations, best practices, and a wide range of topics, from basic usage to advanced topics, showcasing various types of integrations between Daytona and other tools.

### Create a sandbox or snapshot in a specific region

Pass `target` in the sandbox create params, or `regionId` in the snapshot create params, to choose the [region](https://www.daytona.io/docs/en/regions/) for that call. The region is resolved per call: the per-call value, then the client-level `target` (or `DAYTONA_TARGET`), then the organization's default region.

```typescript
import { Daytona } from '@daytona/sdk'

const daytona = new Daytona()
const sandbox = await daytona.create({ target: 'eu' })
const snapshot = await daytona.snapshot.create({ name: 'my-snapshot', image: 'python:3.12', regionId: 'eu' })
```

### Create a sandbox with custom resources

Create a sandbox with [custom resources](https://www.daytona.io/docs/en/sandboxes/#resources) (CPU, memory, disk).

```typescript
import { Daytona, Image } from '@daytona/sdk';

const daytona = new Daytona();
const sandbox = await daytona.create({
    image: Image.debianSlim('3.12'),
    resources: { cpu: 2, memory: 4, disk: 8 }
});
```

### Create an ephemeral sandbox

Create an [ephemeral sandbox](https://www.daytona.io/docs/en/sandboxes/#ephemeral-sandboxes) that is automatically deleted when stopped.

```typescript
import { Daytona } from '@daytona/sdk';

const daytona = new Daytona();
const sandbox = await daytona.create({
    ephemeral: true,
    autoStopInterval: 5
});
```

### Create a sandbox from a snapshot

Create a sandbox from a [snapshot](https://www.daytona.io/docs/en/snapshots/).

```typescript
import { Daytona } from '@daytona/sdk';

const daytona = new Daytona();
const sandbox = await daytona.create({
    snapshot: 'my-snapshot-name',
    language: 'typescript'
});
```

### Execute commands

Execute commands in the sandbox.

```typescript
// Execute a shell command
const response = await sandbox.process.executeCommand('echo "Hello, World!"')
console.log(response.result)

// Run TypeScript code
const response = await sandbox.process.codeRun(`
const x = 10
const y = 20
console.log(\`Sum: \${x + y}\`)
`)
console.log(response.result)
```

### File operations

Upload, download, and search files in the sandbox.

```typescript
// Upload a file
await sandbox.fs.uploadFile(Buffer.from('Hello, World!'), 'path/to/file.txt')

// Download a file
const content = await sandbox.fs.downloadFile('path/to/file.txt')

// Search for files
const matches = await sandbox.fs.findFiles(root_dir, 'search_pattern')
```

### Git operations

Clone, list branches, and add files to the sandbox.

```typescript
// Clone a repository
await sandbox.git.clone('https://github.com/example/repo', 'path/to/clone')

// List branches
const branches = await sandbox.git.branches('path/to/repo')

// Add files
await sandbox.git.add('path/to/repo', ['file1.txt', 'file2.txt'])
```

### Language server protocol

Create and start a language server to get code completions, document symbols, and more.

```typescript
// Create and start a language server
const lsp = await sandbox.createLspServer('typescript', 'path/to/project')
await lsp.start()

// Notify the lsp for the file
await lsp.didOpen('path/to/file.ts')

// Get document symbols
const symbols = await lsp.documentSymbols('path/to/file.ts')

// Get completions
const completions = await lsp.completions('path/to/file.ts', {
  line: 10,
  character: 15,
})
```

## List method return shapes

Each `list` method returns a different shape depending on the resource. The table below shows the exact return type and how to access the elements.

| Method | Return type | Shape | Access elements |
| --- | --- | --- | --- |
| `daytona.snapshot.list(page?, limit?)` | `Promise<PaginatedSnapshots>` | Paginated wrapper | `result.items.forEach(...)` |
| `daytona.secret.list(query?)` | `Promise<ListSecretsResponse>` | Cursor-paginated wrapper | `page.items.forEach(...)` |
| `daytona.volume.list()` | `Promise<Volume[]>` | Bare array | `volumes.forEach(...)` |
| `daytona.list(query?)` | `AsyncIterableIterator<Sandbox>` | Lazy iterator | `for await (const s of daytona.list())` |

`PaginatedSnapshots` and `ListSecretsResponse` are **wrapper objects**, not arrays. Calling `.map()` or `.forEach()` directly on them throws `TypeError: result.map is not a function`. Always go through `.items`:

```typescript
// snapshots — page-number pagination
const result = await daytona.snapshot.list(1, 20)
// result.items  → Snapshot[]
// result.total  → number (total across all pages)
// result.page   → number (current page, 1-indexed)
// result.totalPages → number
result.items.forEach(snapshot => console.log(snapshot.name))

// secrets — cursor pagination
let cursor: string | undefined
do {
  const page = await daytona.secret.list({ cursor, limit: 50 })
  // page.items      → Secret[]
  // page.total      → number
  // page.nextCursor → string | null (null = no more pages)
  page.items.forEach(secret => console.log(secret.name))
  cursor = page.nextCursor ?? undefined
} while (cursor)

// volumes — bare array, iterate directly
const volumes = await daytona.volume.list()
volumes.forEach(vol => console.log(vol.name))

// sandboxes — lazy async iterator, fetches pages on demand
for await (const sandbox of daytona.list({ labels: { env: 'dev' } })) {
  console.log(sandbox.id)
}

// collect every sandbox into an array
const sandboxes = await Array.fromAsync(daytona.list()) // Node.js 22+
```

`daytona.list()` returns `Promise<PaginatedSandboxes>` up to SDK 0.179.0 and an async iterator from 0.180.0. Code that does `(await daytona.list()).items` needs to iterate or collect instead.

## OpenTelemetry and bundled apps

`new Daytona({ otelEnabled: true })` (or `DAYTONA_OTEL_ENABLED=true`) loads the OpenTelemetry SDK and its instrumentation (`@opentelemetry/sdk-node`, `@opentelemetry/instrumentation-http`, the exporter and their dependencies) when the client is created, not when the SDK is imported. Bundlers do not see these packages, so they stay out of your bundle and must be present at runtime. They are installed with `@daytona/sdk`, and the SDK looks for them where it is installed itself, then where the app's entry script (the file passed to `node`) resolves its dependencies. A file in the process working directory is never used for this unless that directory is one of these locations, or the app names it with `otelPackagesDir` (below). `@opentelemetry/api`, which the SDK uses for its own tracing calls, is imported as usual and bundled like any other dependency.

Loading them this way needs Node.js 20.16+ or 22.3+ (or Bun or Deno) when the app imports the SDK as an ES module; with `require('@daytona/sdk')` older Node.js versions work too. Apps that do not enable OpenTelemetry need none of this.

If your server build copies only the files it traces, add the packages to it. With Next.js (`output: 'standalone'` and other traced deployments), add them in `next.config.js`. This is needed even with `serverExternalPackages: ['@daytona/sdk']`, because output tracing cannot follow the runtime load either:

```js
module.exports = {
  output: 'standalone',
  outputFileTracingIncludes: {
    '/**': [
      './node_modules/{@grpc,@js-sdsl,@opentelemetry,@protobufjs}/**/*',
      './node_modules/{acorn,acorn-import-attributes,cjs-module-lexer,es-module-lexer,forwarded-parse}/**/*',
      './node_modules/{import-in-the-middle,module-details-from-path,require-in-the-middle,lodash.camelcase}/**/*',
      './node_modules/{debug,ms,long,protobufjs,yaml,yargs,yargs-parser,y18n,cliui,escalade}/**/*',
      './node_modules/{get-caller-file,require-directory,string-width,strip-ansi,wrap-ansi}/**/*',
      './node_modules/{ansi-regex,ansi-styles,color-convert,color-name,emoji-regex,is-fullwidth-code-point}/**/*',
    ],
  },
}
```

The paths assume npm or Yarn with a hoisted `node_modules` next to `next.config.js`. With pnpm the packages live under `node_modules/.pnpm`, and in a monorepo they may be hoisted to the workspace root: adjust the paths to where they are installed (relative to the project, or to `outputFileTracingRoot` when you set it).

Leaving `@daytona/sdk` unbundled (for example webpack `externals`) helps only when the deployment installs the SDK's dependencies, such as a server shipped with a full `node_modules`.

Next.js standalone output needs no other setting: `server.js` is the entry script and the include above puts the packages in the `node_modules` next to it. The same holds for any bundle started directly with `node` (`node /path/to/bundle.js`) when the bundle's own directory, or one of its parents, has the packages in its `node_modules`. Which directory the process is started in does not matter.

A bundle that does not keep the location of `@daytona/sdk` and is started by a launcher in another directory has to name the directory. This is the case when an app that imports the SDK as an ES module is bundled to CommonJS (for example `esbuild --format=cjs`, which leaves `import.meta.url` empty) or by webpack (which fixes the SDK's location at build time), and the bundle then runs under a function runtime such as AWS Lambda or Azure Functions, or under a process manager, whose own entry script lives elsewhere. Install the packages next to the bundle and set `otelPackagesDir` in code to that directory:

```ts
const daytona = new Daytona({
  otelEnabled: true,
  // The directory whose node_modules holds the OpenTelemetry packages (here: next to the bundle).
  otelPackagesDir: __dirname, // `import.meta.dirname` in an ES module bundle
})
```

`otelPackagesDir` must be an absolute path. It is read only from the configuration object, not from the environment or a `.env` file. The SDK resolves each package as if a file in that directory required it: from the directory's `node_modules`, then from the `node_modules` of each parent directory, so packages hoisted to a parent (for example a workspace root) are found too. The lookup order is the SDK's own location, then `otelPackagesDir`, then the app's entry script.

Without the packages, creating the client with `otelEnabled` throws a `DaytonaError` that names the missing package and shows this snippet. The other Node-only modules the SDK loads lazily (local files for `Image`, context uploads) are bundled and traced as usual.
