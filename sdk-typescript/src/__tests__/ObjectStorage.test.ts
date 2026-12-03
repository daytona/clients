// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

import * as fs from 'fs'
import * as os from 'os'
import * as pathe from 'pathe'
import { DaytonaNotFoundError } from '../errors/DaytonaError'

const mockSend = jest.fn()
const mockUploadDone = jest.fn()
const mockTarCreate = jest.fn()
const mockDynamicImport = jest.fn()
const uploads: MockUpload[] = []
// Hashes the SDK computed before .dockerignore support for the fixtures of the golden test below
const GOLDEN_HASHES = [
  '66e1b82af06e0567962615bceeedc4da',
  'ce255c90ac3eb6a223d68579a7d76aac',
  'a2e4822a98337283e39f7b60acf85ec9',
  '6d7ebb381566e01e2c68f9858601f7c1',
]

class MockS3Client {
  public readonly config: Record<string, unknown>

  constructor(config: Record<string, unknown>) {
    this.config = config
  }

  send(command: { input: Record<string, unknown> }) {
    return mockSend(command)
  }
}

class MockUpload {
  public readonly params: Record<string, unknown>

  constructor(params: Record<string, unknown>) {
    this.params = params
    uploads.push(this)
  }

  done() {
    return mockUploadDone()
  }
}

jest.mock('@aws-sdk/client-s3', () => ({
  S3Client: MockS3Client,
  ListObjectsV2Command: class ListObjectsV2Command {
    input: Record<string, unknown>

    constructor(input: Record<string, unknown>) {
      this.input = input
    }
  },
}))

jest.mock('@aws-sdk/lib-storage', () => ({
  Upload: MockUpload,
}))

jest.mock('../utils/Import', () => ({
  dynamicImport: (...args: unknown[]) => mockDynamicImport(...args),
  dynamicRequire: (moduleName: string) =>
    ({
      fs: jest.requireActual('fs'),
      tinyglobby: jest.requireActual('tinyglobby'),
      'expand-tilde': jest.requireActual('expand-tilde'),
    })[moduleName],
}))

describe('ObjectStorage', () => {
  const originalFs = fs
  const originalStream = require('stream') as typeof import('stream')
  let tempDir = ''

  const makeStorage = async (endpointUrl = 'https://s3.eu-central-1.amazonaws.com', region = 'eu-central-1') => {
    const { ObjectStorage } = await import('../ObjectStorage')
    return new ObjectStorage({
      endpointUrl,
      accessKeyId: 'key',
      secretAccessKey: 'secret',
      sessionToken: 'session',
      bucketName: 'custom-bucket',
      region,
    })
  }

  beforeEach(async () => {
    jest.clearAllMocks()
    uploads.length = 0
    tempDir = await fs.promises.mkdtemp(pathe.join(os.tmpdir(), 'daytona-object-storage-'))

    mockDynamicImport.mockImplementation(async (moduleName: string) => {
      if (moduleName === 'fs') return originalFs
      if (moduleName === 'stream') return originalStream
      if (moduleName === 'tar') {
        return {
          create: mockTarCreate.mockReturnValue({
            pipe: jest.fn(),
          }),
        }
      }
      throw new Error(`Unexpected module: ${moduleName}`)
    })
  })

  afterEach(async () => {
    if (tempDir) {
      await fs.promises.rm(tempDir, { recursive: true, force: true })
    }
  })

  it('configures the s3 client with the provided region and credentials', async () => {
    const storage = await makeStorage('https://s3.us-west-2.amazonaws.com', 'us-west-2')

    const client = storage as unknown as { s3Client: MockS3Client }
    expect(client.s3Client.config).toMatchObject({
      region: 'us-west-2',
      endpoint: 'https://s3.us-west-2.amazonaws.com',
      forcePathStyle: true,
      credentials: {
        accessKeyId: 'key',
        secretAccessKey: 'secret',
        sessionToken: 'session',
      },
    })
  })

  it('uses the provided region regardless of the endpoint host', async () => {
    const storage = await makeStorage('https://storage.example.com', 'us-east-2')

    const client = storage as unknown as { s3Client: MockS3Client }
    expect(client.s3Client.config.region).toBe('us-east-2')
  })

  it('throws when uploading a missing path', async () => {
    const storage = await makeStorage()

    await expect(storage.upload(pathe.join(tempDir, 'missing'), 'org-1', '.')).rejects.toBeInstanceOf(
      DaytonaNotFoundError,
    )
    await expect(storage.upload(pathe.join(tempDir, 'missing'), 'org-1', '.')).rejects.toThrow(
      `Path does not exist: ${pathe.join(tempDir, 'missing')}`,
    )
  })

  it('returns the existing hash without re-uploading when the prefix already exists', async () => {
    const filePath = pathe.join(tempDir, 'a.txt')
    await fs.promises.writeFile(filePath, 'hello')

    const storage = await makeStorage()
    const storageRuntime = storage as unknown as {
      folderExistsInS3: jest.MockedFunction<(prefix: string) => Promise<boolean>>
      uploadAsTar: jest.MockedFunction<(s3Key: string, sourcePath: string, archiveBasePath: string) => Promise<void>>
    }

    const expectedHash = await (
      storage as unknown as { computeHashForPathMd5: (pathStr: string, archiveBasePath: string) => Promise<string> }
    ).computeHashForPathMd5(filePath, '.')

    storageRuntime.folderExistsInS3 = jest.fn().mockResolvedValue(true)
    storageRuntime.uploadAsTar = jest.fn()

    await expect(storage.upload(filePath, 'org-1', '.')).resolves.toBe(expectedHash)
    expect(storageRuntime.folderExistsInS3).toHaveBeenCalledWith(`org-1/${expectedHash}/`)
    expect(storageRuntime.uploadAsTar).not.toHaveBeenCalled()
  })

  it('uploads a tarball when the prefix does not exist', async () => {
    const filePath = pathe.join(tempDir, 'b.txt')
    await fs.promises.writeFile(filePath, 'content')

    const storage = await makeStorage()
    const storageRuntime = storage as unknown as {
      folderExistsInS3: jest.MockedFunction<(prefix: string) => Promise<boolean>>
      uploadAsTar: jest.MockedFunction<(s3Key: string, sourcePath: string, archiveBasePath: string) => Promise<void>>
    }

    const expectedHash = await (
      storage as unknown as { computeHashForPathMd5: (pathStr: string, archiveBasePath: string) => Promise<string> }
    ).computeHashForPathMd5(filePath, '.')

    storageRuntime.folderExistsInS3 = jest.fn().mockResolvedValue(false)
    storageRuntime.uploadAsTar = jest.fn().mockResolvedValue(undefined)

    await expect(storage.upload(filePath, 'org-2', '.')).resolves.toBe(expectedHash)
    expect(storageRuntime.uploadAsTar).toHaveBeenCalledWith(
      `org-2/${expectedHash}/context.tar`,
      filePath,
      '.',
      undefined,
    )
  })

  it('computes stable hashes for files', async () => {
    const filePath = pathe.join(tempDir, 'stable.txt')
    await fs.promises.writeFile(filePath, 'abc123')

    const storage = await makeStorage()
    const runtime = storage as unknown as {
      computeHashForPathMd5: (pathStr: string, archiveBasePath: string) => Promise<string>
    }

    const hashA = await runtime.computeHashForPathMd5(filePath, '.')
    const hashB = await runtime.computeHashForPathMd5(filePath, '.')
    const hashC = await runtime.computeHashForPathMd5(filePath, 'other-base')

    expect(hashA).toHaveLength(32)
    expect(hashA).toBe(hashB)
    expect(hashC).not.toBe(hashA)
  })

  it('hashes directories recursively and includes nested content', async () => {
    const dirPath = pathe.join(tempDir, 'dir')
    await fs.promises.mkdir(pathe.join(dirPath, 'nested'), { recursive: true })
    await fs.promises.writeFile(pathe.join(dirPath, 'nested', 'a.txt'), 'a')
    await fs.promises.writeFile(pathe.join(dirPath, 'nested', 'b.txt'), 'b')

    const storage = await makeStorage()
    const runtime = storage as unknown as {
      computeHashForPathMd5: (pathStr: string, archiveBasePath: string) => Promise<string>
    }

    const hashBefore = await runtime.computeHashForPathMd5(dirPath, 'dir')
    await fs.promises.writeFile(pathe.join(dirPath, 'nested', 'b.txt'), 'updated')
    const hashAfter = await runtime.computeHashForPathMd5(dirPath, 'dir')

    expect(hashBefore).not.toBe(hashAfter)
  })

  it('hashes empty directories without throwing', async () => {
    const dirPath = pathe.join(tempDir, 'empty-dir')
    await fs.promises.mkdir(dirPath)

    const storage = await makeStorage()
    const runtime = storage as unknown as {
      computeHashForPathMd5: (pathStr: string, archiveBasePath: string) => Promise<string>
    }

    await expect(runtime.computeHashForPathMd5(dirPath, 'empty-dir')).resolves.toHaveLength(32)
  })

  it('checks folder existence using ListObjectsV2Command', async () => {
    const storage = await makeStorage()
    const runtime = storage as unknown as {
      folderExistsInS3: (prefix: string) => Promise<boolean>
    }

    mockSend.mockResolvedValueOnce({ Contents: [{ Key: 'a' }] })
    await expect(runtime.folderExistsInS3('org/hash/')).resolves.toBe(true)

    expect(mockSend).toHaveBeenCalledWith(
      expect.objectContaining({
        input: {
          Bucket: 'custom-bucket',
          Prefix: 'org/hash/',
          MaxKeys: 1,
        },
      }),
    )

    mockSend.mockResolvedValueOnce({ Contents: [] })
    await expect(runtime.folderExistsInS3('org/hash/')).resolves.toBe(false)
  })

  it('creates and uploads a tar stream with archive base path', async () => {
    const filePath = pathe.join(tempDir, 'archive', 'a.txt')
    await fs.promises.mkdir(pathe.dirname(filePath), { recursive: true })
    await fs.promises.writeFile(filePath, 'archive-me')

    mockTarCreate.mockReturnValue({ pipe: jest.fn() })
    mockUploadDone.mockResolvedValue(undefined)

    const storage = await makeStorage()
    const runtime = storage as unknown as {
      uploadAsTar: (s3Key: string, sourcePath: string, archiveBasePath: string) => Promise<void>
    }

    await runtime.uploadAsTar('org/hash/context.tar', filePath, '.')

    expect(mockTarCreate).toHaveBeenCalledWith(
      expect.objectContaining({
        cwd: pathe.resolve(filePath),
        portable: true,
        gzip: false,
      }),
      ['.'],
    )
    expect(mockUploadDone).toHaveBeenCalledTimes(1)
  })

  it('uploads the web stream of tar 8 create() and the async iterable of its Pack', async () => {
    const context = pathe.join(tempDir, 'env')
    await fs.promises.mkdir(context, { recursive: true })
    await fs.promises.writeFile(pathe.join(context, 'debug.log'), 'log')
    await fs.promises.writeFile(pathe.join(context, '.dockerignore'), '*.log\n')
    const chunk = new Uint8Array([1, 2, 3])
    const create = jest.fn(
      () =>
        new ReadableStream<Uint8Array>({
          start(controller) {
            controller.enqueue(chunk)
            controller.close()
          },
        }),
    )
    class Pack {
      end() {
        return this
      }
      async *[Symbol.asyncIterator]() {
        yield chunk
      }
    }
    mockDynamicImport.mockImplementation(async (moduleName: string) => {
      if (moduleName === 'fs') return originalFs
      if (moduleName === 'stream') return originalStream
      if (moduleName === 'tar') return { create, Pack }
      throw new Error(`Unexpected module: ${moduleName}`)
    })
    mockUploadDone.mockResolvedValue(undefined)
    const { DockerIgnore } = await import('../utils/DockerIgnore')
    const runtime = (await makeStorage()) as unknown as {
      uploadAsTar: (s3Key: string, sourcePath: string, archiveBasePath: string, dockerignore?: unknown) => Promise<void>
    }
    const uploadedBytes = async () => {
      const body = (uploads[uploads.length - 1].params.params as { Body: NodeJS.ReadableStream }).Body
      const chunks: Buffer[] = []
      for await (const part of body) chunks.push(Buffer.from(part as Buffer))
      return Buffer.concat(chunks)
    }

    await runtime.uploadAsTar('org/hash/context.tar', context, '.')
    expect(create).toHaveBeenCalledTimes(1)
    expect([...(await uploadedBytes())]).toEqual([1, 2, 3])

    const excludeAll = await DockerIgnore.load(fs, pathe.join(context, '.dockerignore'))
    await runtime.uploadAsTar('org/hash/context.tar', pathe.join(context, 'debug.log'), 'debug.log', excludeAll)
    expect(create).toHaveBeenCalledTimes(1)
    expect([...(await uploadedBytes())]).toEqual([1, 2, 3])
  })

  describe('.dockerignore', () => {
    const realTar = jest.requireActual<typeof import('tar')>('tar')

    type Runtime = {
      computeHashForPathMd5: (pathStr: string, archiveBasePath: string, dockerignore?: unknown) => Promise<string>
      uploadAsTar: (s3Key: string, sourcePath: string, archiveBasePath: string, dockerignore?: unknown) => Promise<void>
    }

    const useRealTar = () => {
      mockDynamicImport.mockImplementation(async (moduleName: string) => {
        if (moduleName === 'fs') return originalFs
        if (moduleName === 'stream') return originalStream
        if (moduleName === 'tar') return realTar
        throw new Error(`Unexpected module: ${moduleName}`)
      })
      mockUploadDone.mockResolvedValue(undefined)
    }

    const uploadedArchive = async (): Promise<Buffer> => {
      const body = (uploads[uploads.length - 1].params.params as { Body: NodeJS.ReadableStream }).Body
      const chunks: Buffer[] = []
      for await (const chunk of body) chunks.push(Buffer.from(chunk as Buffer))
      return Buffer.concat(chunks)
    }

    // Reads the ustar headers directly, so the helper works whichever tar major is installed
    const archiveNames = async (archive: Buffer): Promise<string[]> => {
      const names: string[] = []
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
        if (!['x', 'g'].includes(String.fromCharCode(header[156]))) {
          names.push(prefix ? `${prefix}/${field(header, 0, 100)}` : field(header, 0, 100))
        }
        offset += 512 + Math.ceil(size / 512) * 512
      }
      return names
    }

    const makeContext = async (): Promise<string> => {
      const context = pathe.join(tempDir, 'env')
      await fs.promises.mkdir(pathe.join(context, '.venv', 'bin'), { recursive: true })
      await fs.promises.mkdir(pathe.join(context, 'src'), { recursive: true })
      await fs.promises.writeFile(pathe.join(context, '.venv', 'bin', 'python3'), 'host interpreter')
      await fs.promises.writeFile(pathe.join(context, 'src', 'app.py'), 'print(1)')
      await fs.promises.writeFile(pathe.join(context, 'debug.log'), 'log')
      return context
    }

    const load = async (dockerignorePath: string) => {
      const { DockerIgnore } = await import('../utils/DockerIgnore')
      return DockerIgnore.load(fs, dockerignorePath)
    }

    it('leaves excluded entries out of the uploaded archive', async () => {
      useRealTar()
      const context = await makeContext()
      const dockerignorePath = pathe.join(context, '.dockerignore')
      await fs.promises.writeFile(dockerignorePath, '.venv/\n*.log\n')
      const storage = await makeStorage()
      const runtime = storage as unknown as { folderExistsInS3: () => Promise<boolean> }
      runtime.folderExistsInS3 = jest.fn().mockResolvedValue(false)

      await storage.upload(context, 'org-1', 'env', dockerignorePath)

      expect((await archiveNames(await uploadedArchive())).sort()).toEqual([
        'env/',
        'env/.dockerignore',
        'env/src/',
        'env/src/app.py',
      ])
    })

    it('names entries as the unfiltered archive does for a context root', async () => {
      useRealTar()
      const context = await makeContext()
      await fs.promises.writeFile(pathe.join(context, '.dockerignore'), '.venv\n')
      const storage = await makeStorage()
      const runtime = storage as unknown as Runtime

      await runtime.uploadAsTar('org/hash/context.tar', context, '.', await load(pathe.join(context, '.dockerignore')))

      expect((await archiveNames(await uploadedArchive())).sort()).toEqual([
        './',
        './.dockerignore',
        './debug.log',
        './src/',
        './src/app.py',
      ])
    })

    it('produces the same archive as no filtering when the rules exclude nothing', async () => {
      useRealTar()
      const context = await makeContext()
      await fs.promises.writeFile(pathe.join(context, '.dockerignore'), 'nothing-matches-this\n')
      const storage = await makeStorage()
      const runtime = storage as unknown as Runtime

      for (const base of ['env', 'env/', '.']) {
        await runtime.uploadAsTar('org/hash/context.tar', context, base)
        const unfiltered = await uploadedArchive()
        const dockerignore = await load(pathe.join(context, '.dockerignore'))
        await runtime.uploadAsTar('org/hash/context.tar', context, base, dockerignore)
        const filtered = await uploadedArchive()

        expect(await archiveNames(filtered)).toEqual(await archiveNames(unfiltered))
        expect(filtered.equals(unfiltered)).toBe(true)
      }
    })

    it('keeps the archive and hash unchanged when the .dockerignore has no rules', async () => {
      const context = await makeContext()
      const dockerignorePath = pathe.join(context, '.dockerignore')
      await fs.promises.writeFile(dockerignorePath, '# only a comment\n\n')
      const storage = await makeStorage()
      const runtime = storage as unknown as Runtime & { folderExistsInS3: () => Promise<boolean> }
      const legacy = await runtime.computeHashForPathMd5(context, 'env')
      runtime.folderExistsInS3 = jest.fn().mockResolvedValue(false)
      mockUploadDone.mockResolvedValue(undefined)

      await expect(storage.upload(context, 'org-1', 'env', dockerignorePath)).resolves.toBe(legacy)
      expect(mockTarCreate).toHaveBeenCalledWith(expect.not.objectContaining({ noDirRecurse: true }), ['env'])
    })

    it('hashes the kept entries only', async () => {
      const context = await makeContext()
      const dockerignorePath = pathe.join(context, '.dockerignore')
      await fs.promises.writeFile(dockerignorePath, '.venv\n*.log\n')
      const storage = await makeStorage()
      const runtime = storage as unknown as Runtime
      const hash = async () => runtime.computeHashForPathMd5(context, 'env', await load(dockerignorePath))

      const first = await hash()
      expect(first).not.toBe(await runtime.computeHashForPathMd5(context, 'env'))
      await fs.promises.writeFile(pathe.join(context, '.venv', 'bin', 'python3'), 'another interpreter')
      await fs.promises.writeFile(pathe.join(context, 'debug.log'), 'more log')
      expect(await hash()).toBe(first)
      await fs.promises.writeFile(pathe.join(context, 'src', 'app.py'), 'print(2)')
      expect(await hash()).not.toBe(first)
    })

    it('uploads an empty archive for a source the rules exclude entirely', async () => {
      useRealTar()
      const context = await makeContext()
      const dockerignorePath = pathe.join(context, '.dockerignore')
      await fs.promises.writeFile(dockerignorePath, '.venv\n*.log\n')
      const storage = await makeStorage()
      const runtime = storage as unknown as { folderExistsInS3: () => Promise<boolean> }
      runtime.folderExistsInS3 = jest.fn().mockResolvedValue(false)

      for (const [source, base] of [
        [pathe.join(context, '.venv'), '.venv'],
        [pathe.join(context, 'debug.log'), 'debug.log'],
      ]) {
        await expect(storage.upload(source, 'org-1', base, dockerignorePath)).resolves.toHaveLength(32)
        expect(await archiveNames(await uploadedArchive())).toEqual([])
      }
    })

    it('uploads every match of a COPY glob when the rules exclude some of them', async () => {
      useRealTar()
      const { Image } = await import('../Image')
      const context = await makeContext()
      await fs.promises.writeFile(pathe.join(context, 'app.py'), 'print(1)')
      await fs.promises.writeFile(pathe.join(context, 'test_app.py'), 'assert True')
      await fs.promises.writeFile(pathe.join(context, '.dockerignore'), 'test_*.py\n')
      await fs.promises.writeFile(pathe.join(context, 'Dockerfile'), 'FROM python:3.12\nCOPY *.py /app/\n')
      const storage = await makeStorage()
      const runtime = storage as unknown as { folderExistsInS3: () => Promise<boolean> }
      runtime.folderExistsInS3 = jest.fn().mockResolvedValue(false)

      const contexts = Image.fromDockerfile(pathe.join(context, 'Dockerfile')).contextList
      expect(contexts.map((c) => c.archivePath).sort()).toEqual(['app.py', 'test_app.py'])
      const archives: Record<string, string[]> = {}
      for (const c of contexts) {
        await storage.upload(c.sourcePath, 'org-1', c.archivePath, c.dockerignorePath)
        archives[c.archivePath] = await archiveNames(await uploadedArchive())
      }

      expect(archives).toEqual({ 'app.py': ['app.py'], 'test_app.py': [] })
    })

    it('hashes the entries under the names the archive holds them, for every form of the base path', async () => {
      useRealTar()
      const context = await makeContext()
      await fs.promises.writeFile(pathe.join(context, '.dockerignore'), '*.log\n')
      const dockerignore = await load(pathe.join(context, '.dockerignore'))
      const storage = await makeStorage()
      const runtime = storage as unknown as Runtime
      const crypto = require('crypto') as typeof import('crypto')
      const realCreateHash = crypto.createHash

      for (const base of ['', '.', 'env', 'env/']) {
        const hashed: string[] = []
        const spy = jest.spyOn(crypto, 'createHash').mockImplementation((algorithm: string) => {
          const hash = realCreateHash(algorithm)
          const update = hash.update.bind(hash)
          hash.update = ((data: string | Buffer) => {
            const match = typeof data === 'string' ? /^[dfl]\0([^\0]*)\0/.exec(data) : null
            if (match) hashed.push(match[1])
            return update(data)
          }) as typeof hash.update
          return hash
        })
        try {
          await runtime.computeHashForPathMd5(context, base, dockerignore)
        } finally {
          spy.mockRestore()
        }
        await runtime.uploadAsTar('org/hash/context.tar', context, base, dockerignore)
        const archived = await archiveNames(await uploadedArchive())

        expect(hashed.length).toBeGreaterThan(0)
        expect(hashed.map((name) => name.replace(/\/$/, ''))).toEqual(archived.map((name) => name.replace(/\/$/, '')))
      }
    })

    it('keeps the hash of a context without a .dockerignore, whatever order the filesystem lists entries in', async () => {
      // Every directory holds at most one entry, so the legacy hash, which follows the filesystem's
      // listing order, is the same on every filesystem
      const nested = pathe.join(tempDir, 'golden')
      await fs.promises.mkdir(pathe.join(nested, 'src', 'lib'), { recursive: true })
      await fs.promises.writeFile(pathe.join(nested, 'src', 'lib', 'app.py'), 'print(1)\n')
      const withEmptyDir = pathe.join(tempDir, 'golden-empty')
      await fs.promises.mkdir(pathe.join(withEmptyDir, 'empty'), { recursive: true })
      const storage = await makeStorage()
      const runtime = storage as unknown as { folderExistsInS3: () => Promise<boolean> }
      runtime.folderExistsInS3 = jest.fn().mockResolvedValue(true)

      for (const listing of ['as listed', 'reversed']) {
        mockDynamicImport.mockImplementation(async (moduleName: string) => {
          if (moduleName !== 'fs') throw new Error(`Unexpected module: ${moduleName}`)
          if (listing === 'as listed') return originalFs
          return {
            ...originalFs,
            readdirSync: (...args: Parameters<typeof fs.readdirSync>) => [...fs.readdirSync(...args)].reverse(),
          }
        })

        // Existing cached contexts use these values
        const hashes = [
          await storage.upload(nested, 'org-1', '', pathe.join(nested, '.dockerignore')),
          await storage.upload(nested, 'org-1', 'golden', undefined),
          await storage.upload(withEmptyDir, 'org-1', '', pathe.join(withEmptyDir, '.dockerignore')),
          await storage.upload(withEmptyDir, 'org-1', 'golden-empty', undefined),
        ]
        expect([listing, hashes]).toEqual([listing, GOLDEN_HASHES])
      }
    })

    it('fails the upload on a pattern Docker rejects', async () => {
      const context = await makeContext()
      const dockerignorePath = pathe.join(context, '.dockerignore')
      await fs.promises.writeFile(dockerignorePath, '*.log\n[\n')
      const storage = await makeStorage()

      await expect(storage.upload(context, 'org-1', 'env', dockerignorePath)).rejects.toThrow(
        /\.dockerignore:2: invalid pattern/,
      )
      expect(mockSend).not.toHaveBeenCalled()
    })
  })
})
