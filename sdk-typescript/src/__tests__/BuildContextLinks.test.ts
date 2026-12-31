// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

// .dockerignore rules apply to a COPY source reached through a linked directory: a source is matched
// by its path with the links in its parent directories resolved, as well as by the path it is written
// with, and left out of the archive and the hash when either is excluded. A link that is itself the
// source, or an entry of a walked directory, stays a link.

import * as fs from 'fs'
import * as os from 'os'
import * as pathe from 'pathe'

const uploads: Array<{ params: { Body: NodeJS.ReadableStream } }> = []

jest.mock('@aws-sdk/client-s3', () => ({
  S3Client: class {
    send() {
      return Promise.resolve({ Contents: [] })
    }
  },
  ListObjectsV2Command: class {
    constructor(readonly input: Record<string, unknown>) {}
  },
}))

jest.mock('@aws-sdk/lib-storage', () => ({
  Upload: class {
    constructor(readonly params: { params: { Body: NodeJS.ReadableStream } }) {
      uploads.push(params)
    }

    done() {
      return Promise.resolve(undefined)
    }
  },
}))

jest.mock('../utils/Import', () => {
  const modules: Record<string, unknown> = {
    fs: jest.requireActual('fs'),
    stream: jest.requireActual('stream'),
    tar: jest.requireActual('tar'),
    tinyglobby: jest.requireActual('tinyglobby'),
    'expand-tilde': jest.requireActual('expand-tilde'),
  }
  return {
    dynamicImport: async (name: string) => modules[name],
    dynamicRequire: (name: string) => modules[name],
  }
})

const MARKER = 'EXCLUDED-MARKER'
const windows = process.platform === 'win32'
const describeWithLinks = windows ? describe.skip : describe

interface Member {
  type: string
  content: string
}

// Reads the ustar headers directly, so the helper works whichever tar major is installed
const readArchive = (archive: Buffer): Record<string, Member> => {
  const members: Record<string, Member> = {}
  const field = (header: Buffer, start: number, end: number) =>
    header
      .subarray(start, end)
      .toString('utf8')
      .replace(/\0[\s\S]*$/, '')
  for (let offset = 0; offset + 512 <= archive.length;) {
    const header = archive.subarray(offset, offset + 512)
    if (header.every((byte) => byte === 0)) break
    const prefix = field(header, 345, 500)
    const size = parseInt(field(header, 124, 136).trim() || '0', 8)
    const type = String.fromCharCode(header[156])
    if (!['x', 'g'].includes(type)) {
      const name = prefix ? `${prefix}/${field(header, 0, 100)}` : field(header, 0, 100)
      members[name] = { type, content: archive.subarray(offset + 512, offset + 512 + size).toString('utf8') }
    }
    offset += 512 + Math.ceil(size / 512) * 512
  }
  return members
}

// A directory whose entries are found in any case: the temp directory on macOS and Windows, or one
// under CASE_INSENSITIVE_TEST_DIR (for example a tmpfs mounted with casefold). Every probe directory is
// removed again.
const caseInsensitiveBase = ((): string | undefined => {
  const isCaseInsensitive = (dir: string) => {
    fs.writeFileSync(pathe.join(dir, 'probe'), '')
    const found = fs.existsSync(pathe.join(dir, 'PROBE'))
    fs.rmSync(pathe.join(dir, 'probe'))
    return found
  }
  for (const base of [process.env.CASE_INSENSITIVE_TEST_DIR, os.tmpdir()]) {
    if (!base) continue
    let probe: string | undefined
    try {
      probe = fs.mkdtempSync(pathe.join(base, 'daytona-case-probe-'))
      if (isCaseInsensitive(probe)) return base
    } catch {
      // Not usable: try the next candidate
    } finally {
      if (probe) fs.rmSync(probe, { recursive: true, force: true })
    }
  }
  return undefined
})()

describeWithLinks('build context sources reached through linked directories', () => {
  let tempDir = ''
  let caseDir: string | undefined

  beforeEach(() => {
    uploads.length = 0
    tempDir = fs.mkdtempSync(pathe.join(os.tmpdir(), 'daytona-context-links-'))
    caseDir = undefined
  })

  afterEach(() => {
    fs.rmSync(tempDir, { recursive: true, force: true })
    if (caseDir) fs.rmSync(caseDir, { recursive: true, force: true })
  })

  const caseInsensitiveDir = (): string => {
    if (!caseInsensitiveBase) throw new Error('no case-insensitive directory available')
    caseDir = fs.mkdtempSync(pathe.join(caseInsensitiveBase, 'daytona-case-'))
    return caseDir
  }
  const itCaseInsensitive = caseInsensitiveBase ? it : it.skip

  const write = (path: string, content: string): void => {
    fs.mkdirSync(pathe.dirname(path), { recursive: true })
    fs.writeFileSync(path, content, 'utf8')
  }

  // Excluded files, kept files and the links alias_root -> . and alias_sec -> secrets
  const issueTree = (): string => {
    const context = pathe.join(tempDir, 'ctx')
    write(pathe.join(context, '.dockerignore'), '.env\n.git\n*.pem\ncreds/\n**/secrets\n')
    write(pathe.join(context, '.env'), `${MARKER} env`)
    write(pathe.join(context, 'prod.pem'), `${MARKER} pem`)
    write(pathe.join(context, 'creds/key.txt'), `${MARKER} creds`)
    write(pathe.join(context, '.git/config'), `${MARKER} git`)
    write(pathe.join(context, 'secrets/token.txt'), `${MARKER} token`)
    write(pathe.join(context, 'app.py'), 'kept app')
    write(pathe.join(context, '.kept'), 'kept dotfile')
    fs.symlinkSync('.', pathe.join(context, 'alias_root'), 'dir')
    fs.symlinkSync('secrets', pathe.join(context, 'alias_sec'), 'dir')
    write(pathe.join(tempDir, 'outside/x.txt'), 'outside')
    fs.symlinkSync('../outside', pathe.join(context, 'alias_out'), 'dir')
    return context
  }

  // A subdirectory services/foo/assets that is a link to the context root, or a plain one
  const globTree = (rules: string, linked: boolean): string => {
    const context = pathe.join(tempDir, 'ctx')
    write(pathe.join(context, '.dockerignore'), rules)
    write(pathe.join(context, 'prod.pem'), `${MARKER} pem`)
    write(pathe.join(context, 'creds/key.txt'), `${MARKER} creds`)
    write(pathe.join(context, 'app.py'), 'kept app')
    if (linked) {
      fs.mkdirSync(pathe.join(context, 'services/foo'), { recursive: true })
      fs.symlinkSync('../..', pathe.join(context, 'services/foo/assets'), 'dir')
    } else {
      write(pathe.join(context, 'services/foo/assets/logo.svg'), 'kept logo')
    }
    return context
  }

  // An npm workspace: node_modules/app -> ../packages/app
  const workspaceTree = (rules: string): string => {
    const context = pathe.join(tempDir, 'ctx')
    write(pathe.join(context, '.dockerignore'), rules)
    write(pathe.join(context, 'packages/app/.env'), `${MARKER} env`)
    write(pathe.join(context, 'packages/app/index.js'), 'kept index')
    fs.mkdirSync(pathe.join(context, 'node_modules'))
    fs.symlinkSync('../packages/app', pathe.join(context, 'node_modules/app'), 'dir')
    return context
  }

  interface Built {
    members: Record<string, Member>
    hashes: string[]
  }

  const images = async (context: string, source: string, strictContext: boolean) => {
    const { Image } = await import('../Image')
    const dockerfile = pathe.join(context, 'Dockerfile')
    fs.writeFileSync(dockerfile, `FROM alpine\nCOPY ${source} /app/\n`)
    return [
      Image.fromDockerfile(dockerfile, { strictContext }),
      Image.debianSlim('3.12').dockerfileCommands([`COPY ${source} /app/`], context, { strictContext }),
    ]
  }

  // Archives and hashes every context source of an image as a snapshot build uploads it
  const buildSource = async (context: string, source: string, strictContext: boolean): Promise<Built[]> => {
    const { ObjectStorage } = await import('../ObjectStorage')
    const storage = new ObjectStorage({
      endpointUrl: 'https://s3.example',
      accessKeyId: 'k',
      secretAccessKey: 's',
      region: 'r',
    })
    const built: Built[] = []
    for (const image of await images(context, source, strictContext)) {
      const result: Built = { members: {}, hashes: [] }
      for (const c of image.contextList) {
        uploads.length = 0
        result.hashes.push(await storage.upload(c.sourcePath, 'org', c.archivePath, c.dockerignorePath))
        const chunks: Buffer[] = []
        for await (const chunk of uploads[0].params.Body) chunks.push(Buffer.from(chunk as Buffer))
        Object.assign(result.members, readArchive(Buffer.concat(chunks)))
      }
      built.push(result)
    }
    return built
  }

  const leaked = (built: Built): string[] =>
    Object.entries(built.members)
      .filter(([, member]) => member.content.includes(MARKER))
      .map(([name]) => name)
  const contents = (built: Built): string[] =>
    Object.values(built.members)
      .filter((member) => member.type === '0')
      .map((member) => member.content)
  const links = (built: Built): string[] =>
    Object.entries(built.members)
      .filter(([, member]) => member.type === '2')
      .map(([name]) => name.replace(/\/$/, ''))

  describe.each([false, true])('strictContext %s', (strict) => {
    it.each([
      'alias_root/.env',
      'alias_root/prod.pem',
      'alias_root/creds',
      'alias_root/.git',
      'alias_root/.*',
      'alias_sec/token.txt',
    ])('matches %s by its resolved path', async (source) => {
      const context = issueTree()

      for (const built of await buildSource(context, source, strict)) expect(leaked(built)).toEqual([])
    })

    it('does not hash an excluded source reached through a link', async () => {
      const context = issueTree()
      const before = (await buildSource(context, 'alias_root/.env', strict)).map((built) => built.hashes)

      write(pathe.join(context, '.env'), `${MARKER} changed`)

      expect((await buildSource(context, 'alias_root/.env', strict)).map((built) => built.hashes)).toEqual(before)
    })

    it('keeps files reached through a link that the rules keep', async () => {
      const context = issueTree()

      for (const built of await buildSource(context, 'alias_root/app.py', strict)) {
        expect(contents(built)).toEqual(['kept app'])
      }
      for (const built of await buildSource(context, 'alias_root/.*', strict)) {
        expect(leaked(built)).toEqual([])
        expect(contents(built)).toContain('kept dotfile')
      }
    })

    it.each(['.env', 'prod.pem', 'creds', '.git', 'secrets/token.txt'])(
      'archives nothing for a direct copy of %s',
      async (source) => {
        const context = issueTree()

        for (const built of await buildSource(context, source, strict)) expect(built.members).toEqual({})
      },
    )

    it.each([
      ['.', ['alias_root', 'alias_sec']],
      ['alias_root', ['alias_root']],
      ['alias_sec/', ['alias_sec']],
    ])('keeps links as link entries for %s', async (source, expected) => {
      const context = issueTree()

      for (const built of await buildSource(context, source, strict)) {
        expect(leaked(built)).toEqual([])
        for (const link of expected) expect(links(built).some((name) => name.endsWith(link))).toBe(true)
      }
    })

    it.each([
      ['G0', '*.pem\ncreds/\n', false, 'services/foo/assets/*'],
      ['G1', '*.pem\ncreds/\n', true, 'services/foo/assets/*'],
      ['G2', '**/*.pem\n**/creds\n', true, 'services/foo/assets/*'],
      ['G3', '*.pem\ncreds/\n', true, 'services/foo/assets'],
      ['G4', '*.pem\ncreds/\n', true, 'services/foo/'],
    ])('%s: a glob below a directory linked to the root', async (caseName, rules, linked, source) => {
      const context = globTree(rules as string, linked as boolean)

      for (const built of await buildSource(context, source as string, strict)) {
        expect(leaked(built)).toEqual([])
        if (caseName === 'G3' || caseName === 'G4') expect(links(built)).not.toEqual([])
        if (caseName === 'G1' || caseName === 'G2') expect(contents(built)).toContain('kept app')
        if (caseName === 'G0') expect(contents(built)).toContain('kept logo')
      }
    })
  })

  it('refuses a source resolving outside the context with strictContext', async () => {
    const context = issueTree()

    await expect(images(context, 'alias_out/x.txt', true)).rejects.toThrow('outside the build context')
  })

  it.each(['packages/app/.env\n', 'packages/*/.env\n', 'node_modules\n', '**/.env\n'])(
    'matches a workspace link by either name with %j',
    async (rules) => {
      const context = workspaceTree(rules)

      for (const strict of [false, true]) {
        for (const built of await buildSource(context, 'node_modules/app/.env', strict)) {
          expect(leaked(built)).toEqual([])
        }
      }
      for (const built of await buildSource(context, 'packages/app/index.js', false)) {
        expect(contents(built)).toEqual(['kept index'])
      }
    },
  )

  itCaseInsensitive.each(['.ENV', 'SECRETS/token.txt', 'SECRETS', 'Secrets/Token.txt'])(
    'matches %s, written in another case, by its on-disk name',
    async (source) => {
      const context = pathe.join(caseInsensitiveDir(), 'ctx')
      write(pathe.join(context, '.dockerignore'), '.env\nsecrets/\n')
      write(pathe.join(context, '.env'), `${MARKER} env`)
      write(pathe.join(context, 'secrets/token.txt'), `${MARKER} token`)
      for (const strict of [false, true]) {
        for (const built of await buildSource(context, source, strict)) expect(built.members).toEqual({})
      }
    },
  )

  itCaseInsensitive.each(
    ['Proj', 'proj'].flatMap((written) =>
      ['rel_upper/token.txt', 'abs_alias/.env', 'abs_alias/secrets'].map((source) => [written, source]),
    ),
  )('matches a link that spells the context in another case (context %s, source %s)', async (written, source) => {
    const base = caseInsensitiveDir()
    const context = pathe.join(base, 'Proj')
    write(pathe.join(context, '.dockerignore'), '.env\nsecrets/\n')
    write(pathe.join(context, '.env'), `${MARKER} env`)
    write(pathe.join(context, 'secrets/token.txt'), `${MARKER} token`)
    write(pathe.join(context, 'app.py'), 'kept app')
    fs.symlinkSync('../PROJ/secrets', pathe.join(context, 'rel_upper'), 'dir')
    fs.symlinkSync(pathe.join(base, 'PROJ'), pathe.join(context, 'abs_alias'), 'dir')

    // The link resolves inside the context, so strict context checks accept it
    for (const strict of [false, true]) {
      for (const built of await buildSource(pathe.join(base, written), source, strict)) {
        expect(built.members).toEqual({})
      }
      for (const built of await buildSource(pathe.join(base, written), 'abs_alias/app.py', strict)) {
        expect(contents(built)).toContain('kept app')
      }
    }
  })

  // Every stat result reports fileId on device 0, as a file system without usable IDs does
  const withFileId = (fileId: bigint) => {
    const stub = (real: object) =>
      Object.assign(Object.create(Object.getPrototypeOf(real)), real, { dev: 0n, ino: fileId })
    return {
      ...fs,
      statSync: (path: string, options?: object) => stub(fs.statSync(path, options as never) as object),
      lstatSync: (path: string, options?: object) => stub(fs.lstatSync(path, options as never) as object),
    } as unknown as typeof fs
  }

  it('never takes two directories as the same by an unusable file ID', async () => {
    const { isWithinBySameFile } = await import('../utils/DockerIgnore')
    const context = pathe.join(tempDir, 'ctx')
    fs.mkdirSync(pathe.join(context, 'sub'), { recursive: true })
    fs.mkdirSync(pathe.join(tempDir, 'outside'))
    const stub = withFileId(0n)

    expect(isWithinBySameFile(stub, pathe.join(tempDir, 'outside', 'x'), context)).toBe(false)
    // The paths themselves still decide
    expect(isWithinBySameFile(stub, pathe.join(context, 'sub', 'x'), context)).toBe(true)
  })

  itCaseInsensitive('finds the on-disk spelling of a name when file IDs are unusable', async () => {
    const { DockerIgnore } = await import('../utils/DockerIgnore')
    const context = pathe.join(caseInsensitiveDir(), 'ctx')
    write(pathe.join(context, '.dockerignore'), 'secrets/\n')
    write(pathe.join(context, 'secrets/token.txt'), `${MARKER} token`)
    const stub = withFileId(0n)
    const dockerignore = DockerIgnore.load(stub, pathe.join(context, '.dockerignore'))

    expect(dockerignore?.relative(pathe.join(context, 'SECRETS', 'token.txt'), stub)).toBe('secrets/token.txt')
    expect(dockerignore?.relative(pathe.join(context, 'Secrets'), stub)).toBe('secrets')
  })

  it('keeps the names of a context reached through a link', async () => {
    const { DockerIgnore } = await import('../utils/DockerIgnore')
    const real = pathe.join(tempDir, 'real')
    write(pathe.join(real, '.dockerignore'), '.env\n')
    write(pathe.join(real, '.env'), 'env')
    const linked = pathe.join(tempDir, 'linked')
    fs.symlinkSync(real, linked, 'dir')
    const dockerignore = DockerIgnore.load(fs, pathe.join(linked, '.dockerignore'))

    expect(dockerignore?.relative(linked, fs)).toBe('.')
    expect(dockerignore?.relative(pathe.join(linked, '.env'), fs)).toBe('.env')
  })
})

// Runs on every platform, Windows included, where the suite above is skipped
describe('file IDs', () => {
  it('treats 0, and all ones on Windows, as unusable file IDs', async () => {
    const { isKnownFileId } = await import('../utils/DockerIgnore')
    expect(isKnownFileId(0n, false)).toBe(false)
    expect(isKnownFileId(0xffff_ffff_ffff_ffffn, false)).toBe(true)
    expect(isKnownFileId(0xffff_ffff_ffff_ffffn, true)).toBe(false)
    expect(isKnownFileId(42n, true)).toBe(true)
  })
})

// A file system that reports no usable file IDs (ino 0), as some Windows volumes do. Each entry is
// keyed by its canonical path; `aliases` maps other spellings that open it. `realpathSync` keeps the
// spelling it is given, as Node's JavaScript realpath does on Windows; `realpathSync.native` gives the
// canonical spelling when `native` is set.
const aliasFs = (aliases: Record<string, string>, native: boolean) => {
  const files: Record<string, 'dir' | 'file'> = {
    '/ctx': 'dir',
    '/ctx/.dockerignore': 'file',
    '/ctx/secrets': 'dir',
    '/ctx/secrets/token.txt': 'file',
    '/ctx/app.py': 'file',
  }
  const canonical = (path: string) => {
    let result = path
    for (const [alias, target] of Object.entries(aliases)) {
      if (result === alias || result.startsWith(`${alias}/`)) result = target + result.slice(alias.length)
    }
    return result
  }
  const stat = (path: string) => {
    const kind = files[canonical(path)]
    if (!kind) throw Object.assign(new Error(`ENOENT: ${path}`), { code: 'ENOENT' })
    return {
      dev: 0n,
      ino: 0n,
      size: 0n,
      isDirectory: () => kind === 'dir',
      isFile: () => kind === 'file',
      isSymbolicLink: () => false,
    }
  }
  const realpathSync = Object.assign(
    (path: string) => {
      stat(path)
      return path
    },
    native ? { native: (path: string) => (stat(path), canonical(path)) } : {},
  )
  return {
    existsSync: (path: string) => files[canonical(path)] !== undefined,
    statSync: stat,
    lstatSync: stat,
    readFileSync: () => 'secrets/\n',
    readdirSync: (path: string) =>
      Object.keys(files)
        .filter((file) => pathe.dirname(file) === canonical(path) && file !== canonical(path))
        .map((file) => pathe.basename(file)),
    readlinkSync: () => '',
    realpathSync,
  } as unknown as typeof fs
}

describe('on-disk names without usable file IDs', () => {
  const platform = process.platform
  afterEach(() => Object.defineProperty(process, 'platform', { value: platform }))

  const relativeOf = async (stub: typeof fs, written: string) => {
    const { DockerIgnore } = await import('../utils/DockerIgnore')
    const dockerignore = DockerIgnore.load(stub, '/ctx/.dockerignore')
    return dockerignore?.relative(written, stub)
  }

  it('finds a short name through the native realpath', async () => {
    Object.defineProperty(process, 'platform', { value: 'win32' })
    const stub = aliasFs({ '/ctx/SECRE~1': '/ctx/secrets' }, true)

    expect(await relativeOf(stub, '/ctx/SECRE~1/token.txt')).toBe('secrets/token.txt')
    expect(await relativeOf(stub, '/ctx/SECRE~1')).toBe('secrets')
  })

  it('finds a name with a trailing dot or space on Windows even when the realpath keeps it', async () => {
    Object.defineProperty(process, 'platform', { value: 'win32' })
    const stub = aliasFs({ '/ctx/secrets.': '/ctx/secrets', '/ctx/Secrets .': '/ctx/secrets' }, false)

    expect(await relativeOf(stub, '/ctx/secrets./token.txt')).toBe('secrets/token.txt')
    expect(await relativeOf(stub, '/ctx/Secrets .')).toBe('secrets')
  })

  it('keeps distinct directories distinct when the realpath keeps its input', async () => {
    const { isWithinBySameFile } = await import('../utils/DockerIgnore')
    for (const native of [false, true]) {
      const stub = aliasFs({}, native)
      expect(isWithinBySameFile(stub, '/ctx/secrets/token.txt', '/ctx/app.py')).toBe(false)
      expect(isWithinBySameFile(stub, '/ctx/secrets/token.txt', '/ctx')).toBe(true)
    }
  })
})
