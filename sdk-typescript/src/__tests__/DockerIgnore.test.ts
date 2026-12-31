// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

import * as fs from 'fs'
import * as os from 'os'
import * as pathe from 'pathe'
import { DaytonaInvalidArgumentError, DaytonaValidationError } from '../errors/DaytonaError'
import { DockerIgnore, iterContextEntries, parseDockerIgnore } from '../utils/DockerIgnore'

describe('DockerIgnore', () => {
  let tempDir = ''

  beforeEach(() => {
    tempDir = fs.mkdtempSync(pathe.join(os.tmpdir(), 'daytona-dockerignore-'))
  })

  afterEach(() => {
    fs.rmSync(tempDir, { recursive: true, force: true })
  })

  const load = (dir: string, rules: string): DockerIgnore => {
    const dockerignorePath = pathe.join(dir, '.dockerignore')
    fs.writeFileSync(dockerignorePath, rules, 'utf8')
    const dockerignore = DockerIgnore.load(fs, dockerignorePath)
    expect(dockerignore).toBeDefined()
    return dockerignore as DockerIgnore
  }

  const write = (path: string, content: string): void => {
    fs.mkdirSync(pathe.dirname(path), { recursive: true })
    fs.writeFileSync(path, content, 'utf8')
  }

  const archivePaths = (source: string, dockerignore: DockerIgnore): string[] =>
    Array.from(iterContextEntries(fs, source, 'ctx', dockerignore), ([, archivePath]) => archivePath)

  describe('matching', () => {
    // Expectations follow what `docker build` sends for the same rules.
    it.each([
      // Patterns are anchored at the context root, unlike .gitignore.
      ['*.pyc', 'a.pyc', true],
      ['*.pyc', 'src/a.pyc', false],
      ['node_modules', 'node_modules/m/index.js', true],
      ['node_modules', 'src/node_modules/index.js', false],
      ['README.md', 'docs/README.md', false],
      // "**" spans directories, including none.
      ['**/*.pyc', 'a.pyc', true],
      ['**/*.pyc', 'src/deep/a.pyc', true],
      ['**/node_modules', 'src/node_modules/index.js', true],
      ['data/**', 'data/sub/3.csv', true],
      ['x/**/z.txt', 'x/z.txt', true],
      ['x/**/z.txt', 'x/y/w/z.txt', true],
      // "*" and "?" stay within one path segment.
      ['*', 'dir/file', true],
      ['dir/*', 'dir/sub/file', true],
      ['foo?bar', 'fooXbar', true],
      ['foo?bar', 'foo/bar', false],
      ['?.txt', '\u{1F600}.txt', true],
      ['[ab].py', 'a.py', true],
      ['[ab].py', 'c.py', false],
      ['weird\\[1\\].txt', 'weird[1].txt', true],
      // Leading and trailing slashes and dot segments are cleaned away.
      ['/README.md', 'README.md', true],
      ['.venv/', '.venv/bin/python', true],
      ['x/../logs', 'logs/a.log', true],
      // Later rules override earlier ones.
      ['.venv\n!.venv/keep.txt', '.venv/keep.txt', false],
      ['.venv\n!.venv/keep.txt', '.venv/bin/python', true],
      ['*.py\n!*.py', 'a.py', false],
      ['*.py\n!*.py\n*.py', 'a.py', true],
      // A rule skipped for a parent directory is not checked against that parent again, so
      // repeating an exclusion after an exception does not re-exclude what is inside it.
      ['d\n!d/keep\nd', 'd/keep', false],
      ['d\n!d/keep\nd', 'd/other', true],
      ['d\n!d/keep\n**/d', 'd/keep', false],
      ['node_modules\n!node_modules/local\n**/node_modules', 'node_modules/local/index.js', false],
      ['node_modules\n!node_modules/local\n**/node_modules', 'src/node_modules/index.js', true],
      ['d\n!d/sub\nd/sub/keep', 'd/sub/keep', true],
      ['d\n!d/sub\nd/sub/keep', 'd/sub/other', false],
      // Bracket expressions follow Go's regexp, POSIX classes included.
      ['[[:alpha:]]*', 'app.py', true],
      ['[[:alpha:]]*', '9.txt', false],
      ['[[:digit:][:upper:]]*', 'Upper.txt', true],
      ['[^a-m]*', 'zeta', true],
      ['[^a-m]*', 'alpha', false],
      ['[!a]*', '!x', true],
      ['\\d*', '9.txt', true],
      ['a\\sb', 'a b', true],
      ['a\\sb', 'a\u00a0b', false],
      // Go's \S inside a class is everything but its five spaces.
      ['[\\S]', '\u00a0', true],
      ['[\\S]', '\v', true],
      ['[\\S]', '\u2003', true],
      ['[\\S]', ' ', false],
      ['[a\\S]', 'x', true],
      ['[a\\S]', ' ', false],
      ['[^\\S]', '\t', true],
      ['[^\\S]', '\u00a0', false],
      ['[^a\\S]', ' ', true],
      ['[^ \\S]', ' ', false],
      ['[^ \\S]', '\t', true],
      // Go regexp escapes, alternation and repetition reach Docker's regexp as they are.
      ['\\x41*', 'A1', true],
      ['\\x{55}*', 'Upper.txt', true],
      ['\\101*', 'A1', true],
      ['tab\\tx', 'tab\tx', true],
      ['[\\x41-\\x5a]*', 'Upper.txt', true],
      ['\\Qa\\E.py', 'a.py', true],
      ['a|U*', 'app.py', true],
      ['a|U*', 'Upper.txt', true],
      ['a|U*', 'b.py', false],
      ['*.p{1}y', 'a.py', true],
      ['x{,2}*', 'x{,2}z', true],
      ['*.{py,txt}', 'a.{py,txt}', true],
      ['*.{py,txt}', 'a.py', false],
      ['Up$*', 'Up$1', true],
      ['Up$*', 'Up', false],
      ['a*', 'a\nb', true],
      // Go's end of text, never before a final newline.
      ['[a]', 'a\n', false],
      ['a\\z', 'a\n', false],
      ['a\\z', 'a', true],
      // Comments, blank lines and "." match nothing.
      ['# a.py\n\n.', 'a.py', false],
      ['\ufeffa.py\r\n', 'a.py', true],
    ])('%j excludes %j: %s', (rules, path, excluded) => {
      expect(load(tempDir, rules).excludes(path)).toBe(excluded)
    })

    // Negated POSIX classes and \s/\S, alone, mixed and inside a negated class, as moby/patternmatcher
    // v0.6.1 matches them. Names have the pattern's length, so every row reaches the class.
    it.each([
      ['[[:^alpha:]]*', 'app.py', false],
      ['[[:^alpha:]]*', '9.txt', true],
      ['[[:^alpha:]]*', '_x', true],
      ['[[:^alpha:]]*', ' x', true],
      ['[[:^alpha:]]*', '\u000bx', true],
      ['[[:^alpha:]]*', '\u00a0x', true],
      ['[^[:^alpha:]]*', 'app.py', true],
      ['[^[:^alpha:]]*', '9.txt', false],
      ['[^[:^alpha:]]*', '_x', false],
      ['[^[:^alpha:]]*', ' x', false],
      ['[^[:^alpha:]]*', '\u000bx', false],
      ['[^[:^alpha:]]*', '\u00a0x', false],
      ['[a[:^alpha:]]x', 'ax', true],
      ['[a[:^alpha:]]x', 'bx', false],
      ['[a[:^alpha:]]x', 'Ax', false],
      ['[a[:^alpha:]]x', '1x', true],
      ['[a[:^alpha:]]x', '_x', true],
      ['[a[:^alpha:]]x', '.x', true],
      ['[a[:^alpha:]]x', ' x', true],
      ['[a[:^alpha:]]x', '\tx', true],
      ['[a[:^alpha:]]x', '\u000bx', true],
      ['[a[:^alpha:]]x', '\u00a0x', true],
      ['[^a[:^alpha:]]x', 'ax', false],
      ['[^a[:^alpha:]]x', 'bx', true],
      ['[^a[:^alpha:]]x', 'Ax', true],
      ['[^a[:^alpha:]]x', '1x', false],
      ['[^a[:^alpha:]]x', '_x', false],
      ['[^a[:^alpha:]]x', '.x', false],
      ['[^a[:^alpha:]]x', ' x', false],
      ['[^a[:^alpha:]]x', '\tx', false],
      ['[^a[:^alpha:]]x', '\u000bx', false],
      ['[^a[:^alpha:]]x', '\u00a0x', false],
      ['[[:^digit:][:^alpha:]]x', 'ax', true],
      ['[[:^digit:][:^alpha:]]x', 'bx', true],
      ['[[:^digit:][:^alpha:]]x', 'Ax', true],
      ['[[:^digit:][:^alpha:]]x', '1x', true],
      ['[[:^digit:][:^alpha:]]x', '_x', true],
      ['[[:^digit:][:^alpha:]]x', '.x', true],
      ['[[:^digit:][:^alpha:]]x', ' x', true],
      ['[[:^digit:][:^alpha:]]x', '\tx', true],
      ['[[:^digit:][:^alpha:]]x', '\u000bx', true],
      ['[[:^digit:][:^alpha:]]x', '\u00a0x', true],
      ['[^[:^digit:][:^alpha:]]x', 'ax', false],
      ['[^[:^digit:][:^alpha:]]x', 'bx', false],
      ['[^[:^digit:][:^alpha:]]x', 'Ax', false],
      ['[^[:^digit:][:^alpha:]]x', '1x', false],
      ['[^[:^digit:][:^alpha:]]x', '_x', false],
      ['[^[:^digit:][:^alpha:]]x', '.x', false],
      ['[^[:^digit:][:^alpha:]]x', ' x', false],
      ['[^[:^digit:][:^alpha:]]x', '\tx', false],
      ['[^[:^digit:][:^alpha:]]x', '\u000bx', false],
      ['[^[:^digit:][:^alpha:]]x', '\u00a0x', false],
      ['[[:^space:]]x', 'ax', true],
      ['[[:^space:]]x', 'bx', true],
      ['[[:^space:]]x', 'Ax', true],
      ['[[:^space:]]x', '1x', true],
      ['[[:^space:]]x', '_x', true],
      ['[[:^space:]]x', '.x', true],
      ['[[:^space:]]x', ' x', false],
      ['[[:^space:]]x', '\tx', false],
      ['[[:^space:]]x', '\u000bx', false],
      ['[[:^space:]]x', '\u00a0x', true],
      ['[[:^alpha:]\\S]x', 'ax', true],
      ['[[:^alpha:]\\S]x', 'bx', true],
      ['[[:^alpha:]\\S]x', 'Ax', true],
      ['[[:^alpha:]\\S]x', '1x', true],
      ['[[:^alpha:]\\S]x', '_x', true],
      ['[[:^alpha:]\\S]x', '.x', true],
      ['[[:^alpha:]\\S]x', ' x', true],
      ['[[:^alpha:]\\S]x', '\tx', true],
      ['[[:^alpha:]\\S]x', '\u000bx', true],
      ['[[:^alpha:]\\S]x', '\u00a0x', true],
      ['[^[:^space:]\\S]x', 'ax', false],
      ['[^[:^space:]\\S]x', 'bx', false],
      ['[^[:^space:]\\S]x', 'Ax', false],
      ['[^[:^space:]\\S]x', '1x', false],
      ['[^[:^space:]\\S]x', '_x', false],
      ['[^[:^space:]\\S]x', '.x', false],
      ['[^[:^space:]\\S]x', ' x', true],
      ['[^[:^space:]\\S]x', '\tx', true],
      ['[^[:^space:]\\S]x', '\u000bx', false],
      ['[^[:^space:]\\S]x', '\u00a0x', false],
      ['[[:^space:]\\S]x', 'ax', true],
      ['[[:^space:]\\S]x', 'bx', true],
      ['[[:^space:]\\S]x', 'Ax', true],
      ['[[:^space:]\\S]x', '1x', true],
      ['[[:^space:]\\S]x', '_x', true],
      ['[[:^space:]\\S]x', '.x', true],
      ['[[:^space:]\\S]x', ' x', false],
      ['[[:^space:]\\S]x', '\tx', false],
      ['[[:^space:]\\S]x', '\u000bx', true],
      ['[[:^space:]\\S]x', '\u00a0x', true],
      ['[^[:^space:]\\s]x', 'ax', false],
      ['[^[:^space:]\\s]x', 'bx', false],
      ['[^[:^space:]\\s]x', 'Ax', false],
      ['[^[:^space:]\\s]x', '1x', false],
      ['[^[:^space:]\\s]x', '_x', false],
      ['[^[:^space:]\\s]x', '.x', false],
      ['[^[:^space:]\\s]x', ' x', false],
      ['[^[:^space:]\\s]x', '\tx', false],
      ['[^[:^space:]\\s]x', '\u000bx', true],
      ['[^[:^space:]\\s]x', '\u00a0x', false],
      ['[\\s[:^alpha:]]x', 'ax', false],
      ['[\\s[:^alpha:]]x', 'bx', false],
      ['[\\s[:^alpha:]]x', 'Ax', false],
      ['[\\s[:^alpha:]]x', '1x', true],
      ['[\\s[:^alpha:]]x', '_x', true],
      ['[\\s[:^alpha:]]x', '.x', true],
      ['[\\s[:^alpha:]]x', ' x', true],
      ['[\\s[:^alpha:]]x', '\tx', true],
      ['[\\s[:^alpha:]]x', '\u000bx', true],
      ['[\\s[:^alpha:]]x', '\u00a0x', true],
      ['[^\\s[:^alpha:]]x', 'ax', true],
      ['[^\\s[:^alpha:]]x', 'bx', true],
      ['[^\\s[:^alpha:]]x', 'Ax', true],
      ['[^\\s[:^alpha:]]x', '1x', false],
      ['[^\\s[:^alpha:]]x', '_x', false],
      ['[^\\s[:^alpha:]]x', '.x', false],
      ['[^\\s[:^alpha:]]x', ' x', false],
      ['[^\\s[:^alpha:]]x', '\tx', false],
      ['[^\\s[:^alpha:]]x', '\u000bx', false],
      ['[^\\s[:^alpha:]]x', '\u00a0x', false],
      ['[a\\S]x', 'ax', true],
      ['[a\\S]x', 'bx', true],
      ['[a\\S]x', 'Ax', true],
      ['[a\\S]x', '1x', true],
      ['[a\\S]x', '_x', true],
      ['[a\\S]x', '.x', true],
      ['[a\\S]x', ' x', false],
      ['[a\\S]x', '\tx', false],
      ['[a\\S]x', '\u000bx', true],
      ['[a\\S]x', '\u00a0x', true],
      ['[^a\\S]x', 'ax', false],
      ['[^a\\S]x', 'bx', false],
      ['[^a\\S]x', 'Ax', false],
      ['[^a\\S]x', '1x', false],
      ['[^a\\S]x', '_x', false],
      ['[^a\\S]x', '.x', false],
      ['[^a\\S]x', ' x', true],
      ['[^a\\S]x', '\tx', true],
      ['[^a\\S]x', '\u000bx', false],
      ['[^a\\S]x', '\u00a0x', false],
      ['[^a\\s]x', 'ax', false],
      ['[^a\\s]x', 'bx', true],
      ['[^a\\s]x', 'Ax', true],
      ['[^a\\s]x', '1x', true],
      ['[^a\\s]x', '_x', true],
      ['[^a\\s]x', '.x', true],
      ['[^a\\s]x', ' x', false],
      ['[^a\\s]x', '\tx', false],
      ['[^a\\s]x', '\u000bx', true],
      ['[^a\\s]x', '\u00a0x', true],
      ['[\\s]x', 'ax', false],
      ['[\\s]x', 'bx', false],
      ['[\\s]x', 'Ax', false],
      ['[\\s]x', '1x', false],
      ['[\\s]x', '_x', false],
      ['[\\s]x', '.x', false],
      ['[\\s]x', ' x', true],
      ['[\\s]x', '\tx', true],
      ['[\\s]x', '\u000bx', false],
      ['[\\s]x', '\u00a0x', false],
      ['\\sx', 'ax', false],
      ['\\sx', 'bx', false],
      ['\\sx', 'Ax', false],
      ['\\sx', '1x', false],
      ['\\sx', '_x', false],
      ['\\sx', '.x', false],
      ['\\sx', ' x', true],
      ['\\sx', '\tx', true],
      ['\\sx', '\u000bx', false],
      ['\\sx', '\u00a0x', false],
      ['\\Sx', 'ax', true],
      ['\\Sx', 'bx', true],
      ['\\Sx', 'Ax', true],
      ['\\Sx', '1x', true],
      ['\\Sx', '_x', true],
      ['\\Sx', '.x', true],
      ['\\Sx', ' x', false],
      ['\\Sx', '\tx', false],
      ['\\Sx', '\u000bx', true],
      ['\\Sx', '\u00a0x', true],
    ])('Go negated class %j excludes %j: %s', (rules, path, excluded) => {
      expect(load(tempDir, rules).excludes(path)).toBe(excluded)
    })

    // Docker fails the build on each of these, so uploading the rest would fail open.
    it.each([
      '[',
      '!',
      'abc\\',
      '[]a]',
      '[-a]',
      '[a-]',
      '[z-a]',
      '[[:foo:]]',
      '[[:^foo:]]',
      '[[:constructor:]]',
      'a{1001}*',
      'b{2,1}*',
      '*{2}',
      '\\1a',
      'a\\é',
    ])('rejects %j', (rule) => {
      const dockerignorePath = pathe.join(tempDir, '.dockerignore')
      fs.writeFileSync(dockerignorePath, `*.log\n${rule}\n`, 'utf8')

      expect(() => DockerIgnore.load(fs, dockerignorePath)).toThrow(DaytonaInvalidArgumentError)
      expect(() => DockerIgnore.load(fs, dockerignorePath)).toThrow(DaytonaValidationError)
      expect(() => DockerIgnore.load(fs, dockerignorePath)).toThrow(/\.dockerignore:2: invalid pattern/)
    })

    it('rejects a class name that is not a POSIX class, prototype names included', () => {
      for (const name of ['constructor', '^constructor', 'toString', '^foo']) {
        expect(() => parseDockerIgnore(`[[:${name}:]]\n`, '.dockerignore')).toThrow(
          `unsupported character class [:${name}:]`,
        )
      }
    })

    it('rejects Unicode classes', () => {
      expect(() => parseDockerIgnore('\\p{Lu}*\n', '.dockerignore')).toThrow(/unsupported escape \\p/)
    })

    it('treats a backslash as a separator on Windows', () => {
      const dockerignore = new DockerIgnore(tempDir, parseDockerIgnore('build\\out\n', '.dockerignore', true))

      expect(dockerignore.excludes('build/out/a.o')).toBe(true)
      expect(dockerignore.excludes('build/keep.txt')).toBe(false)
    })

    it('never excludes the context root', () => {
      expect(load(tempDir, '**').excludes('.')).toBe(false)
    })

    it('loads a missing or empty .dockerignore as undefined', () => {
      const dockerignorePath = pathe.join(tempDir, '.dockerignore')
      expect(DockerIgnore.load(fs, undefined)).toBeUndefined()
      expect(DockerIgnore.load(fs, dockerignorePath)).toBeUndefined()
      fs.writeFileSync(dockerignorePath, '# nothing\n\n', 'utf8')
      expect(DockerIgnore.load(fs, dockerignorePath)).toBeUndefined()
    })

    it('does not filter paths outside the context', () => {
      const context = pathe.join(tempDir, 'ctx')
      fs.mkdirSync(context)
      const outside = pathe.join(tempDir, 'elsewhere.txt')
      fs.writeFileSync(outside, 'outside', 'utf8')
      const dockerignore = load(context, '*\n')

      expect(dockerignore.relative(outside)).toBeUndefined()
      expect(archivePaths(outside, dockerignore)).toEqual(['ctx'])
    })
  })

  describe('context entries', () => {
    it('skips excluded entries and lists parents before children', () => {
      write(pathe.join(tempDir, 'src/deep/b.py'), 'b')
      write(pathe.join(tempDir, 'src/a.pyc'), 'a')
      write(pathe.join(tempDir, 'a.pyc'), 'a')
      write(pathe.join(tempDir, 'app.py'), 'app')
      const dockerignore = load(tempDir, '*.pyc\n')

      const paths = archivePaths(tempDir, dockerignore)
      expect([...paths].sort()).toEqual([
        'ctx',
        'ctx/.dockerignore',
        'ctx/app.py',
        'ctx/src',
        'ctx/src/a.pyc',
        'ctx/src/deep',
        'ctx/src/deep/b.py',
      ])
      for (const path of paths) expect(paths.indexOf(pathe.dirname(path))).toBeLessThan(paths.indexOf(path))
    })

    it('brings the excluded parents of a re-included file', () => {
      write(pathe.join(tempDir, '.venv/lib/keep.txt'), 'keep')
      write(pathe.join(tempDir, '.venv/python3'), 'host interpreter')
      const dockerignore = load(tempDir, '.venv\n!.venv/lib/keep.txt\n')

      expect([...archivePaths(tempDir, dockerignore)].sort()).toEqual([
        'ctx',
        'ctx/.dockerignore',
        'ctx/.venv',
        'ctx/.venv/lib',
        'ctx/.venv/lib/keep.txt',
      ])
    })

    it('leaves out an excluded source directory entirely', () => {
      write(pathe.join(tempDir, '.venv/bin/python3'), 'host interpreter')
      const dockerignore = load(tempDir, '.venv\n')

      expect(archivePaths(pathe.join(tempDir, '.venv'), dockerignore)).toEqual([])
      expect(archivePaths(pathe.join(tempDir, '.venv/bin/python3'), dockerignore)).toEqual([])
    })

    it('matches a nested source with the rules of its parent directories', () => {
      write(pathe.join(tempDir, 'd/keep'), 'keep')
      write(pathe.join(tempDir, 'd/other'), 'other')
      write(pathe.join(tempDir, 'd/sub/keep'), 'keep')
      const reapplied = load(tempDir, 'd\n!d/keep\nd\n')

      expect(archivePaths(pathe.join(tempDir, 'd'), reapplied)).toEqual(['ctx', 'ctx/keep'])
      expect(archivePaths(pathe.join(tempDir, 'd/keep'), reapplied)).toEqual(['ctx'])
      expect(archivePaths(pathe.join(tempDir, 'd/sub/keep'), load(tempDir, 'd\n'))).toEqual([])
    })

    it('does not walk an excluded directory without exceptions', () => {
      write(pathe.join(tempDir, 'node_modules/pkg/index.js'), 'js')
      const dockerignore = load(tempDir, 'node_modules\n!keep.txt\n')
      const listed: string[] = []
      const recordingFs = {
        ...fs,
        readdirSync: (path: string) => {
          listed.push(pathe.relative(tempDir, path) || '.')
          return fs.readdirSync(path)
        },
      } as unknown as typeof fs

      const paths = Array.from(iterContextEntries(recordingFs, tempDir, 'ctx', dockerignore), ([, path]) => path)

      expect(paths).toEqual(['ctx', 'ctx/.dockerignore'])
      expect(listed).toEqual(['.'])
    })

    it('keeps symlinks as links and does not follow them', () => {
      const outside = pathe.join(tempDir, 'outside')
      write(pathe.join(outside, 'secret.txt'), 'secret')
      const context = pathe.join(tempDir, 'ctx')
      fs.mkdirSync(context)
      fs.symlinkSync(outside, pathe.join(context, 'link'), 'dir')
      const dockerignore = load(context, '*.log\n')

      expect([...archivePaths(context, dockerignore)].sort()).toEqual(['ctx', 'ctx/.dockerignore', 'ctx/link'])
      expect(archivePaths(pathe.join(context, 'link'), dockerignore)).toEqual(['ctx'])
    })
  })
})
