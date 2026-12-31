# Daytona Python SDK

The official Python SDK for [Daytona](https://daytona.io), a secure and elastic infrastructure for running AI-generated code. Daytona provides full composable computers — [sandboxes](https://www.daytona.io/docs/en/sandboxes/) — that you can manage programmatically using the Daytona SDK.

The SDK provides an interface for sandbox management, file system operations, Git operations, language server protocol support, process and code execution, and computer use. For more information, see the [documentation](https://www.daytona.io/docs/en/python-sdk/).

## Installation

Install the package using **pip**:

```bash
pip install "daytona<1"
```

The `<1` pin keeps you on the 0.x line: `daytona` 2.x is a new major version with breaking changes.

## Get API key

Generate an API key from the [Daytona Dashboard ↗](https://app.daytona.io/dashboard/keys) to authenticate SDK requests and access Daytona services. For more information, see the [API keys](https://www.daytona.io/docs/en/api-keys/) documentation.

## Configuration

Configure the SDK using [environment variables](https://www.daytona.io/docs/en/configuration/#environment-variables) or by passing a [configuration object](https://www.daytona.io/docs/en/configuration/#configuration-in-code):

- `DAYTONA_API_KEY`: Your Daytona [API key](https://www.daytona.io/docs/en/api-keys/)
- `DAYTONA_API_URL`: The Daytona [API URL](https://www.daytona.io/docs/en/tools/api/)
- `DAYTONA_TARGET`: Default [region](https://www.daytona.io/docs/en/regions/) for sandboxes and snapshots (e.g. `us`, `eu`); a per-call `target` / `region_id` overrides it

```python
from daytona import Daytona, DaytonaConfig

# Initialize with environment variables
daytona = Daytona()

# Initialize with configuration object
config = DaytonaConfig(
    api_key="YOUR_API_KEY",
    api_url="YOUR_API_URL",
    target="us"
)
```

### Customer-owned build-context storage

Both `Daytona` and `AsyncDaytona` forward the configured `target` (or
`DAYTONA_TARGET`) to object-storage push access when uploading local `Image`
contexts, for snapshot creation and sandbox creation from an image. Snapshot
`CreateSnapshotParams.region_id` overrides the client target. Upload access and
creation use the same captured region.

Set an explicit custom target even if it is the organization's default: without an SDK
target, creation keeps its server-side default but push access is unqualified.
See the [build-context storage guide](../BUILD_CONTEXT_STORAGE.md) for the required
server deployment, IAM/runner setup, release order, and failure behavior.

## Create a sandbox

Create a sandbox to run your code securely in an isolated environment.

```python
from daytona import Daytona, DaytonaConfig

config = DaytonaConfig(api_key="YOUR_API_KEY")
daytona = Daytona(config)
sandbox = daytona.create()
response = sandbox.process.code_run('print("Hello World")')

# delete() returns once the deletion request is accepted; wait=True returns once the sandbox is destroyed
sandbox.delete(wait=True)
```

## Examples and guides

Daytona provides [examples](https://www.daytona.io/docs/en/getting-started/#examples) and [guides](https://www.daytona.io/docs/en/guides/) for common sandbox operations, best practices, and a wide range of topics, from basic usage to advanced topics, showcasing various types of integrations between Daytona and other tools.

### Create a sandbox or snapshot in a specific region

Pass `target` in the sandbox create params, or `region_id` in `CreateSnapshotParams`, to choose the [region](https://www.daytona.io/docs/en/regions/) for that call. The region is resolved per call: the per-call value, then the client-level `target` (or `DAYTONA_TARGET`), then the organization's default region.

```python
from daytona import CreateSandboxFromSnapshotParams, CreateSnapshotParams, Daytona

daytona = Daytona()
sandbox = daytona.create(CreateSandboxFromSnapshotParams(target="eu"))
snapshot = daytona.snapshot.create(CreateSnapshotParams(name="my-snapshot", image="python:3.12", region_id="eu"))
```

### Create a sandbox with custom resources

Create a sandbox with [custom resources](https://www.daytona.io/docs/en/sandboxes/#resources) (CPU, memory, disk).

```python
from daytona import Daytona, CreateSandboxFromImageParams, Image, Resources

daytona = Daytona()
sandbox = daytona.create(
    CreateSandboxFromImageParams(
        image=Image.debian_slim("3.12"),
        resources=Resources(cpu=2, memory=4, disk=8)
    )
)
```

### Create an ephemeral sandbox

Create an [ephemeral sandbox](https://www.daytona.io/docs/en/sandboxes/#ephemeral-sandboxes) that is automatically deleted when stopped.

```python
from daytona import Daytona, CreateSandboxFromSnapshotParams

daytona = Daytona()
sandbox = daytona.create(
    CreateSandboxFromSnapshotParams(ephemeral=True, auto_stop_interval=5)
)
```

### Create a sandbox from a snapshot

Create a sandbox from a [snapshot](https://www.daytona.io/docs/en/snapshots/).

```python
from daytona import Daytona, CreateSandboxFromSnapshotParams

daytona = Daytona()
sandbox = daytona.create(
    CreateSandboxFromSnapshotParams(
        snapshot="my-snapshot-name",
        language="python"
    )
)
```

### Execute Commands

Execute commands in the sandbox.

```python
# Execute a shell command
response = sandbox.process.exec('echo "Hello, World!"')
print(response.result)

# Run Python code
response = sandbox.process.code_run('''
x = 10
y = 20
print(f"Sum: {x + y}")
''')
print(response.result)
```

### File Operations

Upload, download, and search files in the sandbox.

```python
# Upload a file
sandbox.fs.upload_file(b'Hello, World!', 'path/to/file.txt')

# Download a file
content = sandbox.fs.download_file('path/to/file.txt')

# Search for files
matches = sandbox.fs.find_files(root_dir, 'search_pattern')
```

### Git Operations

Clone, list branches, and add files to the sandbox.

```python
# Clone a repository
sandbox.git.clone('https://github.com/example/repo', 'path/to/clone')

# List branches
branches = sandbox.git.branches('path/to/repo')

# Add files
sandbox.git.add('path/to/repo', ['file1.txt', 'file2.txt'])
```

### Language Server Protocol

Create and start a language server to get code completions, document symbols, and more.

```python
# Create and start a language server
lsp = sandbox.create_lsp_server('python', 'path/to/project')
lsp.start()

# Notify the lsp for the file
lsp.did_open('path/to/file.py')

# Get document symbols
symbols = lsp.document_symbols('path/to/file.py')

# Get completions
completions = lsp.completions('path/to/file.py', {"line": 10, "character": 15})
```

Code in [\_sync](./src/daytona/_sync/) directory shouldn't be edited directly. It should be generated from the corresponding async code in the [\_async](./src/daytona/_async/) directory using the SDK generation scripts in the [scripts](./scripts/) directory.

## List method return shapes

Each `list` method returns a different shape depending on the resource. The table below shows the exact return type and how to access the elements.

| Method | Return type (sync) | Return type (async) | Shape | Access elements |
| --- | --- | --- | --- | --- |
| `daytona.snapshot.list(page?, limit?)` | `PaginatedSnapshots` | `PaginatedSnapshots` | Paginated wrapper | `result.items` |
| `daytona.secret.list(cursor?, limit?, ...)` | `ListSecretsResponse` | `ListSecretsResponse` | Cursor-paginated wrapper | `page.items` |
| `daytona.volume.list()` | `list[Volume]` | `list[Volume]` | Bare list | iterate directly |
| `daytona.list(query?)` | `Iterator[Sandbox]` | `AsyncIterator[Sandbox]` | Lazy iterator | `for sandbox in daytona.list()` |

`PaginatedSnapshots` and `ListSecretsResponse` are **wrapper objects**, not lists. Calling list methods like `.append()` directly on them raises `AttributeError`. Always go through `.items`:

```python
# snapshots — page-number pagination
result = daytona.snapshot.list(page=1, limit=20)
# result.items       → list[Snapshot]
# result.total       → int (total across all pages)
# result.page        → int (current page, 1-indexed)
# result.total_pages → int
for snapshot in result.items:
    print(snapshot.name)

# secrets — cursor pagination
cursor = None
while True:
    page = daytona.secret.list(cursor=cursor, limit=50)
    # page.items       → list[Secret]
    # page.total       → int
    # page.next_cursor → str | None (None = no more pages)
    for secret in page.items:
        print(secret.name)
    if page.next_cursor is None:
        break
    cursor = page.next_cursor

# volumes — bare list, iterate directly
volumes = daytona.volume.list()
for vol in volumes:
    print(vol.name)

# sandboxes — lazy iterator, fetches pages on demand
from daytona import ListSandboxesQuery

for sandbox in daytona.list(ListSandboxesQuery(labels={"env": "dev"})):
    print(sandbox.id)
```

The async client (`AsyncDaytona`) uses the same field names. Replace `for sandbox in` with `async for sandbox in` for the sandbox iterator.
