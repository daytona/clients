/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { ListObjectsV2Command, S3Client } from '@aws-sdk/client-s3'
import { Upload } from '@aws-sdk/lib-storage'
import * as crypto from 'crypto'
import * as pathe from 'pathe'
import { DaytonaNotFoundError } from './errors/DaytonaError'
import { buildContextError } from './utils/BuildContextError'
import { DockerIgnore, iterContextEntries } from './utils/DockerIgnore'
import type { DockerIgnoreFs } from './utils/DockerIgnore'
import { dynamicImport } from './utils/Import'
import { WithInstrumentation } from './utils/otel.decorator'

/**
 * The entries of a source the rules keep, as `[local path, archive path]`, named and ordered as the
 * tar packer names and orders them when it recurses from the (normalized) archive base path: a
 * directory's entries after all entries of the level above. An archive of them that excludes
 * nothing is therefore unchanged, and the hash and the archive use the same names.
 */
function keptArchiveEntries(
  fs: DockerIgnoreFs,
  sourcePath: string,
  archiveBasePath: string,
  dockerignore: DockerIgnore,
): Array<readonly [string, string]> {
  const kept = Array.from(
    iterContextEntries(fs, pathe.resolve(sourcePath), pathe.normalize(archiveBasePath), dockerignore),
  )
  // Every kept entry's parent directory is kept too, so it is placed below its parent
  const children = new Map<string, Array<readonly [string, string]>>()
  for (const entry of kept.slice(1)) {
    const parent = pathe.dirname(entry[0])
    const siblings = children.get(parent)
    if (siblings) siblings.push(entry)
    else children.set(parent, [entry])
  }
  const ordered = kept.slice(0, 1)
  for (let index = 0; index < ordered.length; index++) {
    for (const child of children.get(ordered[index][0]) ?? []) ordered.push(child)
  }
  return ordered.length === kept.length ? ordered : kept
}

/**
 * Configuration for the ObjectStorage class.
 *
 * @interface
 * @property {string} endpointUrl - The endpoint URL for the object storage service.
 * @property {string} accessKeyId - The access key ID for the object storage service.
 * @property {string} secretAccessKey - The secret access key for the object storage service.
 * @property {string} [sessionToken] - The session token for the object storage service. Used for temporary credentials.
 * @property {string} [bucketName] - The name of the bucket to use.
 * @property {string} region - The region of the storage backend.
 */
export interface ObjectStorageConfig {
  endpointUrl: string
  accessKeyId: string
  secretAccessKey: string
  sessionToken?: string
  bucketName?: string
  region: string
}

/**
 * ObjectStorage class for interacting with object storage services.
 *
 * @class
 * @param {ObjectStorageConfig} config - The configuration for the object storage service.
 */
export class ObjectStorage {
  private bucketName: string
  private s3Client: S3Client

  constructor(config: ObjectStorageConfig) {
    this.bucketName = config.bucketName || 'daytona-volume-builds'
    this.s3Client = new S3Client({
      region: config.region,
      endpoint: config.endpointUrl,
      credentials: {
        accessKeyId: config.accessKeyId,
        secretAccessKey: config.secretAccessKey,
        sessionToken: config.sessionToken,
      },
      forcePathStyle: true,
    })
  }

  /**
   * Upload a file or directory to object storage.
   *
   * @param {string} path - The path to the file or directory to upload.
   * @param {string} organizationId - The organization ID to use for the upload.
   * @param {string} archiveBasePath - The base path to use for the archive.
   * @param {string} [dockerignorePath] - The `.dockerignore` of the build context the path belongs to.
   * Entries it excludes are neither uploaded nor hashed.
   * @returns {Promise<string>} The hash of the uploaded file or directory.
   */
  @WithInstrumentation()
  async upload(
    path: string,
    organizationId: string,
    archiveBasePath: string,
    dockerignorePath?: string,
  ): Promise<string> {
    const fs = await dynamicImport('fs', '"upload" is not supported: ')

    if (!fs.existsSync(path)) {
      const errMsg = `Path does not exist: ${path}`
      throw new DaytonaNotFoundError(errMsg)
    }

    const dockerignore = DockerIgnore.load(fs, dockerignorePath)

    // Compute hash for the path
    const pathHash = await this.computeHashForPathMd5(path, archiveBasePath, dockerignore)

    // Define the S3 prefix
    const prefix = `${organizationId}/${pathHash}/`
    const s3Key = `${prefix}context.tar`

    try {
      if (await this.folderExistsInS3(prefix)) {
        return pathHash
      }
      await this.uploadAsTar(s3Key, path, archiveBasePath, dockerignore)
    } catch (error) {
      if (error instanceof Error && 'path' in error && 'syscall' in error) {
        throw error
      }
      // Sanitize inside the decorated upload boundary, not after it records the raw storage error.
      throw buildContextError(error, 'Failed to upload build context to object storage')
    }

    return pathHash
  }

  /**
   * Compute a hash for a file or directory.
   *
   * @param {string} pathStr - The path to the file or directory to hash.
   * @param {string} archiveBasePath - The base path to use for the archive.
   * @param {DockerIgnore} [dockerignore] - The rules whose exclusions to leave out.
   * @returns {Promise<string>} The hash of the file or directory.
   */
  private async computeHashForPathMd5(
    pathStr: string,
    archiveBasePath: string,
    dockerignore?: DockerIgnore,
  ): Promise<string> {
    const fs = await dynamicImport('fs', '"computeHashForPathMd5" is not supported: ')

    const md5Hasher = crypto.createHash('md5')
    const absPathStr = pathe.resolve(pathStr)

    md5Hasher.update(archiveBasePath)

    if (dockerignore) {
      // Hash exactly the entries the archive holds, under the names it holds them
      for (const [localPath, archivePath] of keptArchiveEntries(fs, absPathStr, archiveBasePath, dockerignore)) {
        const stat = fs.lstatSync(localPath)
        if (stat.isSymbolicLink()) {
          md5Hasher.update(`l\0${archivePath}\0${fs.readlinkSync(localPath)}\0`)
        } else if (stat.isDirectory()) {
          md5Hasher.update(`d\0${archivePath}\0`)
        } else {
          md5Hasher.update(`f\0${archivePath}\0${stat.size}\0`)
          await this.hashFile(localPath, md5Hasher)
        }
      }
      return md5Hasher.digest('hex')
    }

    if (fs.statSync(absPathStr).isFile()) {
      // For files, hash the content
      await this.hashFile(absPathStr, md5Hasher)
    } else {
      // For directories, recursively hash all files and their paths
      await this.hashDirectory(absPathStr, pathStr, md5Hasher)
    }

    return md5Hasher.digest('hex')
  }

  /**
   * Recursively hash a directory and its contents.
   *
   * @param {string} dirPath - The path to the directory to hash.
   * @param {string} basePath - The base path to use for the hash.
   * @param {crypto.Hash} hasher - The hasher to use for the hash.
   * @returns {Promise<void>} A promise that resolves when the directory has been hashed.
   */
  private async hashDirectory(dirPath: string, basePath: string, hasher: crypto.Hash): Promise<void> {
    const fs = await dynamicImport('fs', '"hashDirectory" is not supported: ')

    const entries = fs.readdirSync(dirPath, { withFileTypes: true })
    const hasSubdirs = entries.some((e) => e.isDirectory())
    const hasFiles = entries.some((e) => e.isFile())

    if (!hasSubdirs && !hasFiles) {
      // Empty directory
      const relDir = pathe.relative(basePath, dirPath)
      hasher.update(relDir)
    }

    for (const entry of entries) {
      const fullPath = pathe.join(dirPath, entry.name)

      if (entry.isDirectory()) {
        await this.hashDirectory(fullPath, basePath, hasher)
      } else if (entry.isFile()) {
        const relPath = pathe.relative(basePath, fullPath)
        hasher.update(relPath)

        await this.hashFile(fullPath, hasher)
      }
    }
  }

  /**
   * Hash a file.
   *
   * @param {string} filePath - The path to the file to hash.
   * @param {crypto.Hash} hasher - The hasher to use for the hash.
   * @returns {Promise<void>} A promise that resolves when the file has been hashed.
   */
  private async hashFile(filePath: string, hasher: crypto.Hash): Promise<void> {
    const fs = await dynamicImport('fs', '"hashFile" is not supported: ')

    await new Promise<void>((resolve, reject) => {
      const stream = fs.createReadStream(filePath, { highWaterMark: 8192 })
      stream.on('data', (chunk) => hasher.update(chunk))
      stream.on('end', resolve)
      stream.on('error', reject)
    })
  }

  /**
   * Check if a prefix (folder) exists in S3.
   *
   * @param {string} prefix - The prefix to check.
   * @returns {Promise<boolean>} True if the prefix exists, false otherwise.
   */
  private async folderExistsInS3(prefix: string): Promise<boolean> {
    const response = await this.s3Client.send(
      new ListObjectsV2Command({
        Bucket: this.bucketName,
        Prefix: prefix,
        MaxKeys: 1,
      }),
    )

    return !!response.Contents && response.Contents.length > 0
  }

  /**
   * Create a tar archive of the specified path and upload it to S3.
   *
   * @param {string} s3Key - The key to use for the uploaded file.
   * @param {string} sourcePath - The path to the file or directory to upload.
   * @param {string} archiveBasePath - The base path to use for the archive.
   * @param {DockerIgnore} [dockerignore] - The rules whose exclusions to leave out.
   */
  private async uploadAsTar(s3Key: string, sourcePath: string, archiveBasePath: string, dockerignore?: DockerIgnore) {
    const importErrorPrefix = '"uploadAsTar" is not supported: '
    const tar = await dynamicImport('tar', importErrorPrefix)
    const stream = await dynamicImport('stream', importErrorPrefix)

    sourcePath = pathe.resolve(sourcePath)
    const normalizedSourcePath = pathe.normalize(sourcePath)
    const normalizedArchiveBasePath = pathe.normalize(archiveBasePath)

    let basePrefix: string

    if (normalizedArchiveBasePath === '.') {
      // When archiveBasePath is empty (normalized to '.'), use the normalizedSourcePath as cwd and the '.' as target
      basePrefix = normalizedSourcePath
    } else {
      // Normal case: extract the base prefix by removing archiveBasePath from the end
      basePrefix = normalizedSourcePath.slice(0, normalizedSourcePath.length - normalizedArchiveBasePath.length)
    }

    let tarStream
    if (dockerignore) {
      const fs = await dynamicImport('fs', importErrorPrefix)
      const entries = keptArchiveEntries(fs, sourcePath, archiveBasePath, dockerignore).map(
        ([, archivePath]) => archivePath,
      )
      const options = { cwd: basePrefix, portable: true, gzip: false, noDirRecurse: true }
      if (entries.length > 0) {
        tarStream = tar.create(options, entries)
      } else {
        // The rules exclude the whole source: upload an empty archive, as Docker sends nothing for it
        tarStream = new tar.Pack(options)
        tarStream.end()
      }
    } else {
      tarStream = tar.create(
        {
          cwd: basePrefix,
          portable: true,
          gzip: false,
        },
        [normalizedArchiveBasePath],
      )
    }

    // tar 7 returns a Node.js stream; tar 8 returns a web ReadableStream from create() and an async
    // iterable of chunks from Pack
    let body
    if (typeof tarStream.pipe === 'function') {
      body = new stream.PassThrough()
      tarStream.pipe(body)
    } else {
      body = stream.Readable.from(tarStream, { objectMode: false })
    }

    const uploader = new Upload({
      client: this.s3Client,
      params: {
        Bucket: this.bucketName,
        Key: s3Key,
        Body: body,
      },
    })

    await uploader.done()
  }
}
