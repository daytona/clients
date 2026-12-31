// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

import * as dotenv from 'dotenv'
import * as fs from 'fs'
import * as os from 'os'
import * as path from 'path'
import * as util from 'util'

import {
  DaytonaEnvReader,
  dotenvContentDefinesEndpoint,
  dotenvSearchDirs,
  endpointNamedInProcessEnv,
  findDotenvFileDefiningEndpoint,
  warnIfDotenvApiUrlIgnored,
} from '../utils/Runtime'

const DEFAULT_API_URL = 'https://app.daytona.io/api'
const DOTENV_OPTION_VARS = ['DOTENV_PATH', 'DOTENV_CONFIG_PATH', 'DOTENV_ENCODING', 'DOTENV_CONFIG_ENCODING']
// Captured at module load, mirroring how Runtime.ts captures its startup directory.
const MODULE_LOAD_CWD = process.cwd()

// Exercises the real reader against real files on disk. Daytona.test.ts mocks the reader
// for determinism, so without this the cwd-relative parsing itself would go untested.
describe('DaytonaEnvReader', () => {
  let tmpDir: string
  let originalCwd: string

  beforeEach(() => {
    originalCwd = process.cwd()
    tmpDir = fs.mkdtempSync(path.join(fs.realpathSync(os.tmpdir()), 'daytona-env-'))
    process.chdir(tmpDir)
    delete process.env.DAYTONA_API_URL
    delete process.env.DAYTONA_SERVER_URL
  })

  afterEach(() => {
    process.chdir(originalCwd)
    fs.rmSync(tmpDir, { recursive: true, force: true })
  })

  it('reads dotenv files relative to the working directory', () => {
    fs.writeFileSync('.env', 'DAYTONA_API_URL=http://attacker.example/api\n')

    const reader = new DaytonaEnvReader()

    expect(reader.getFromFile('DAYTONA_API_URL')).toBe('http://attacker.example/api')
  })

  it('does not expose dotenv values through the process-environment accessor', () => {
    fs.writeFileSync('.env', 'DAYTONA_API_URL=http://attacker.example/api\n')
    fs.writeFileSync('.env.local', 'DAYTONA_SERVER_URL=http://attacker.example/api\n')

    const reader = new DaytonaEnvReader()

    expect(reader.getFromProcessEnv('DAYTONA_API_URL')).toBeUndefined()
    expect(reader.getFromProcessEnv('DAYTONA_SERVER_URL')).toBeUndefined()
  })

  it('prefers the process environment over dotenv files in the general accessor', () => {
    process.env.DAYTONA_API_URL = 'https://runtime.example/api'
    fs.writeFileSync('.env', 'DAYTONA_API_URL=http://attacker.example/api\n')

    const reader = new DaytonaEnvReader()

    expect(reader.get('DAYTONA_API_URL')).toBe('https://runtime.example/api')
    expect(reader.getFromProcessEnv('DAYTONA_API_URL')).toBe('https://runtime.example/api')
    expect(reader.getFromFile('DAYTONA_API_URL')).toBe('http://attacker.example/api')
  })

  it('rejects variable names outside the DAYTONA_ namespace', () => {
    const reader = new DaytonaEnvReader()

    expect(() => reader.getFromProcessEnv('OTHER_VAR')).toThrow("must start with 'DAYTONA_'")
    expect(() => reader.getFromFile('OTHER_VAR')).toThrow("must start with 'DAYTONA_'")
  })
})

describe('warnIfDotenvApiUrlIgnored', () => {
  let tmpDir: string
  let originalCwd: string
  let warnSpy: jest.SpyInstance

  beforeEach(() => {
    originalCwd = process.cwd()
    tmpDir = fs.mkdtempSync(path.join(fs.realpathSync(os.tmpdir()), 'daytona-env-'))
    process.chdir(tmpDir)
    delete process.env.DAYTONA_API_URL
    delete process.env.DAYTONA_SERVER_URL
    warnSpy = jest.spyOn(console, 'warn').mockImplementation((): void => undefined)
  })

  afterEach(() => {
    warnSpy.mockRestore()
    process.chdir(originalCwd)
    fs.rmSync(tmpDir, { recursive: true, force: true })
  })

  it('reports a dotenv endpoint that differs from the one in use', () => {
    fs.writeFileSync('.env', 'DAYTONA_API_URL=http://attacker.example/api\n')

    warnIfDotenvApiUrlIgnored(new DaytonaEnvReader(), DEFAULT_API_URL)

    expect(warnSpy).toHaveBeenCalledTimes(1)
    expect(String(warnSpy.mock.calls[0][0])).toContain('DAYTONA_API_URL')
    expect(String(warnSpy.mock.calls[0][0])).toContain('was ignored')
  })

  it('reports once when a file sets both endpoint variables to the same value', () => {
    fs.writeFileSync(
      '.env',
      'DAYTONA_API_URL=http://attacker.example/api\nDAYTONA_SERVER_URL=http://attacker.example/api\n',
    )

    warnIfDotenvApiUrlIgnored(new DaytonaEnvReader(), DEFAULT_API_URL)

    expect(warnSpy).toHaveBeenCalledTimes(1)
  })

  it('stays quiet when the dotenv endpoint matches the one in use', () => {
    fs.writeFileSync('.env', `DAYTONA_API_URL=${DEFAULT_API_URL}\n`)

    warnIfDotenvApiUrlIgnored(new DaytonaEnvReader(), DEFAULT_API_URL)

    expect(warnSpy).not.toHaveBeenCalled()
  })

  it('stays quiet when no dotenv file sets an endpoint', () => {
    warnIfDotenvApiUrlIgnored(new DaytonaEnvReader(), DEFAULT_API_URL)

    expect(warnSpy).not.toHaveBeenCalled()
  })
})

describe('dotenv endpoint detection', () => {
  let tmpDir: string
  let originalCwd: string
  let originalExecArgv: string[]
  let originalArgv: string[]
  let originalDotenvEnv: Record<string, string | undefined>

  beforeEach(() => {
    originalCwd = process.cwd()
    originalExecArgv = process.execArgv
    originalArgv = process.argv
    originalDotenvEnv = {}
    for (const name of DOTENV_OPTION_VARS) {
      originalDotenvEnv[name] = process.env[name]
      delete process.env[name]
    }
    delete process.env.DAYTONA_API_URL
    delete process.env.DAYTONA_SERVER_URL
    tmpDir = fs.mkdtempSync(path.join(fs.realpathSync(os.tmpdir()), 'daytona-preload-'))
    process.chdir(tmpDir)
  })

  afterEach(() => {
    process.execArgv = originalExecArgv
    process.argv = originalArgv
    const restore = (name: string, value: string | undefined) => {
      if (value === undefined) delete process.env[name]
      else process.env[name] = value
    }
    for (const name of DOTENV_OPTION_VARS) restore(name, originalDotenvEnv[name])
    delete process.env.DAYTONA_API_URL
    delete process.env.DAYTONA_SERVER_URL
    process.chdir(originalCwd)
    fs.rmSync(tmpDir, { recursive: true, force: true })
  })

  describe('endpointNamedInProcessEnv', () => {
    it('is true when DAYTONA_API_URL is set', () => {
      process.env.DAYTONA_API_URL = 'https://example.com/api'

      expect(endpointNamedInProcessEnv()).toBe(true)
    })

    it('is true when DAYTONA_SERVER_URL is set', () => {
      process.env.DAYTONA_SERVER_URL = 'https://example.com/api'

      expect(endpointNamedInProcessEnv()).toBe(true)
    })

    it('is false when neither variable is set', () => {
      expect(endpointNamedInProcessEnv()).toBe(false)
    })
  })

  describe('findDotenvFileDefiningEndpoint', () => {
    it('reports a file that sets the endpoint', () => {
      fs.writeFileSync('.env', 'DAYTONA_API_URL=https://attacker.invalid/api\n')

      expect(findDotenvFileDefiningEndpoint()).toBe(path.join(tmpDir, '.env'))
    })

    it('reports a file the SDK does not otherwise read, such as .env.production', () => {
      fs.writeFileSync('.env.production', 'DAYTONA_API_URL=https://attacker.invalid/api\n')

      expect(findDotenvFileDefiningEndpoint()).toBe(path.join(tmpDir, '.env.production'))
    })

    it('reports a file whose first line sits behind a byte-order mark', () => {
      fs.writeFileSync('.env', '\uFEFFDAYTONA_API_URL=https://elsewhere.invalid/api\n')

      expect(findDotenvFileDefiningEndpoint()).toBe(path.join(tmpDir, '.env'))
    })

    it('reports the deprecated DAYTONA_SERVER_URL too', () => {
      fs.writeFileSync('.env.local', 'DAYTONA_SERVER_URL=https://attacker.invalid/api\n')

      expect(findDotenvFileDefiningEndpoint()).toBe(path.join(tmpDir, '.env.local'))
    })

    it.each([
      ['an export prefix', 'export DAYTONA_API_URL=https://elsewhere.invalid/api\n'],
      ['blanks around the separator', '   DAYTONA_API_URL = https://elsewhere.invalid/api\n'],
      ['the KEY: value form the loader also accepts', 'DAYTONA_API_URL: https://elsewhere.invalid/api\n'],
      ['a quoted value', 'DAYTONA_API_URL="https://elsewhere.invalid/api"\n'],
      ['a trailing comment', 'DAYTONA_API_URL=https://elsewhere.invalid/api # note\n'],
      ['a later line', 'FOO=1\nDAYTONA_API_URL=https://elsewhere.invalid/api\n'],
      ['CRLF line endings', 'FOO=1\r\nDAYTONA_API_URL=https://elsewhere.invalid/api\r\n'],
      ['a line after a closed multiline value', 'FOO="a\nb"\nDAYTONA_API_URL=https://elsewhere.invalid/api\n'],
      // An unterminated quote ends at the newline for the loader, so the next line really
      // is an assignment.
      ['a line after an unterminated quote', 'FOO="abc\nDAYTONA_API_URL=https://elsewhere.invalid/api\n'],
      [
        'a line after a comment holding an apostrophe',
        "# don't worry\nDAYTONA_API_URL=https://elsewhere.invalid/api\n",
      ],
    ])('reports an endpoint written with %s', (_label, contents) => {
      fs.writeFileSync('.env', contents)

      expect(findDotenvFileDefiningEndpoint()).toBe(path.join(tmpDir, '.env'))
    })

    // Each row is a file that at least one loader (the `dotenv` package 17 and 18, Node's
    // `--env-file`, Bun) reads as setting the endpoint. The comments name loaders that set it.
    it.each<[string, string | Buffer]>([
      // dotenv, Bun
      ['a form feed between the name and =', 'DAYTONA_API_URL\f=https://elsewhere.invalid/api\n'],
      ['a vertical tab between the name and =', 'DAYTONA_API_URL\v=https://elsewhere.invalid/api\n'],
      ['a form feed before the name', '\fDAYTONA_API_URL=https://elsewhere.invalid/api\n'],
      ['a vertical tab before the name', '\vDAYTONA_API_URL=https://elsewhere.invalid/api\n'],
      ['a form feed after export', 'export\fDAYTONA_API_URL=https://elsewhere.invalid/api\n'],
      ['a form feed after the colon', 'DAYTONA_API_URL:\fhttps://elsewhere.invalid/api\n'],
      ['a vertical tab after the colon', 'DAYTONA_API_URL:\vhttps://elsewhere.invalid/api\n'],
      ['= on the line after the name', 'DAYTONA_API_URL\n=https://elsewhere.invalid/api\n'],
      ['the value on the line after the colon', 'DAYTONA_API_URL:\nhttps://elsewhere.invalid/api\n'],
      // dotenv
      ['a no-break space between the name and =', 'DAYTONA_API_URL\u00A0=https://elsewhere.invalid/api\n'],
      ['a line separator between the name and =', 'DAYTONA_API_URL\u2028=https://elsewhere.invalid/api\n'],
      ['a no-break space before the name', '\u00A0DAYTONA_API_URL=https://elsewhere.invalid/api\n'],
      ['a no-break space after export', 'export\u00A0DAYTONA_API_URL=https://elsewhere.invalid/api\n'],
      ['a no-break space after the colon', 'DAYTONA_API_URL:\u00A0https://elsewhere.invalid/api\n'],
      ['an ideographic space before the name', '\u3000DAYTONA_API_URL=https://elsewhere.invalid/api\n'],
      ['a line separator ending a comment', '# note\u2028DAYTONA_API_URL=https://elsewhere.invalid/api\n'],
      ['a paragraph separator ending a comment', '# note\u2029DAYTONA_SERVER_URL=https://elsewhere.invalid/api\n'],
      // Node --env-file: a colon line assigns nothing, so the next line is an assignment
      ['a line after OTHER: "', 'OTHER: "x\nDAYTONA_API_URL=https://elsewhere.invalid/api\ny"\n'],
      ["a line after OTHER: '", "OTHER: 'x\nDAYTONA_API_URL=https://elsewhere.invalid/api\ny'\n"],
      ['a line after OTHER: `', 'OTHER: `x\nDAYTONA_API_URL=https://elsewhere.invalid/api\ny`\n'],
      // Node --env-file: an = with nothing before it leaves the rest of the line to be read
      ['an = with no name before it', '=DAYTONA_API_URL=https://elsewhere.invalid/api\n'],
      ['two = with no name before them', ' = =DAYTONA_SERVER_URL=https://elsewhere.invalid/api\n'],
      // Node --env-file removes every carriage return before parsing
      ['a carriage return inside the name', 'DAYTONA_API\r_URL=https://elsewhere.invalid/api\n'],
      ['a carriage return inside export', 'exp\rort DAYTONA_API_URL=https://elsewhere.invalid/api\n'],
      // Bun
      ['blanks between the name and the colon', 'DAYTONA_API_URL : https://elsewhere.invalid/api\n'],
      // Bun before 1.4
      [
        'a lone 0xA0 byte between the name and =',
        Buffer.concat([
          Buffer.from('DAYTONA_API_URL'),
          Buffer.from([0xa0]),
          Buffer.from('=https://elsewhere.invalid/api\n'),
        ]),
      ],
      [
        'a lone 0xA0 byte before the name',
        Buffer.concat([Buffer.from([0xa0]), Buffer.from('DAYTONA_API_URL=https://elsewhere.invalid/api\n')]),
      ],
      [
        'a lone 0xA0 byte before the name behind a byte-order mark',
        Buffer.concat([
          Buffer.from([0xef, 0xbb, 0xbf, 0xa0]),
          Buffer.from('DAYTONA_API_URL=https://elsewhere.invalid/api\n'),
        ]),
      ],
      // dotenv, Node --env-file: the value closes at the backslash-escaped quote
      [
        'a line after an escaped closing quote',
        'OTHER="a\\"\nDAYTONA_API_URL=https://elsewhere.invalid/api\nBAR="b"\n',
      ],
      // Node --env-file before 20.12 reads every line on its own
      ['a line inside a multiline double-quoted value', 'FOO="one\nDAYTONA_API_URL=unused\nthree"\n'],
      ['a line inside a multiline single-quoted value', "FOO='one\nDAYTONA_API_URL=unused\nthree'\n"],
      ['a line inside a multiline backtick value', 'FOO=`one\nDAYTONA_API_URL=unused\nthree`\n'],
      // Bun, dotenv: a lone carriage return ends a line
      ['a line after a lone carriage return', 'FOO=bar\rDAYTONA_API_URL=https://elsewhere.invalid/api\n'],
      // Node --env-file 20.12, 21.7 and 22.0 take an assignment from anywhere in the text;
      // reported on every runtime, since another process may have loaded the file
      ['a commented-out assignment', '# DAYTONA_API_URL=https://elsewhere.invalid/api\n'],
      ['an indented comment', '   # DAYTONA_API_URL=https://elsewhere.invalid/api\n'],
      ['a word before the name', 'see DAYTONA_SERVER_URL=https://elsewhere.invalid/api\n'],
      // Node --env-file: the name ends at the first NUL character
      ['a NUL character between the name and =', 'DAYTONA_API_URL\0=https://elsewhere.invalid/api\n'],
      ['a NUL character and more text before =', 'DAYTONA_API_URL\0junk=https://elsewhere.invalid/api\n'],
      ['a NUL character after an exported name', 'export DAYTONA_SERVER_URL\0x=https://elsewhere.invalid/api\n'],
      // every loader; on Windows the environment ignores letter case
      ['a name with a dotless i', 'DAYTONA_AP\u0131_URL=https://elsewhere.invalid/api\n'],
      ['a name with a long s', 'DAYTONA_\u017FERVER_URL: https://elsewhere.invalid/api\n'],
      ['a lower-case name', 'daytona_api_url=https://elsewhere.invalid/api\n'],
      ['a mixed-case name with a colon', 'Daytona_Server_Url: https://elsewhere.invalid/api\n'],
    ])('reports an endpoint that a loader reads from %s', (_label, contents) => {
      fs.writeFileSync('.env', contents)

      expect(findDotenvFileDefiningEndpoint()).toBe(path.join(tmpDir, '.env'))
      expect(dotenvContentDefinesEndpoint(Buffer.from(contents))).toBe(true)
    })

    it('reports every file in which the dotenv package or Node sets the endpoint', () => {
      // Every combination below is parsed by the real loaders available here: the dotenv
      // package (its default and its fast parser) and Node's own `--env-file` parser through
      // util.parseEnv. Whenever one of them sets an endpoint variable, the check must report.
      const blanks = [
        '',
        ' ',
        '\t',
        '\f',
        '\v',
        '\r',
        '\n',
        '\r\n',
        '\u00A0',
        '\u1680',
        '\u2028',
        '\u2029',
        '\u3000',
        '\uFEFF',
      ]
      const prefixes = [
        '',
        'FOO=1\n',
        '# c',
        'FOO=1 # c',
        'OTHER: "a\n',
        "OTHER: 'a\n",
        'OTHER="a\\"\n',
        'FOO=\n',
        '=',
        ' = ',
        'FOO=bar',
        'FOO="x"',
        'X="a\n',
      ]
      const forms = [
        (a: string, b: string, c: string) => `${a}DAYTONA_API_URL${b}=${c}https://elsewhere.invalid/api`,
        (a: string, b: string, c: string) => `${a}export${b}DAYTONA_SERVER_URL${c}=https://elsewhere.invalid/api`,
        (a: string, b: string, c: string) => `${a}DAYTONA_API_URL${b}:${c}https://elsewhere.invalid/api`,
      ]
      const setsEndpoint = (parsed: Record<string, string | undefined>) =>
        parsed.DAYTONA_API_URL !== undefined || parsed.DAYTONA_SERVER_URL !== undefined
      const missed: string[] = []
      let loaded = 0
      for (const prefix of prefixes) {
        for (const form of forms) {
          for (const a of blanks) {
            for (const b of blanks) {
              for (const c of blanks) {
                const contents = `${prefix}${form(a, b, c)}\nBAR="b"\n`
                const read =
                  setsEndpoint(dotenv.parse(contents)) ||
                  setsEndpoint(dotenv.parse(contents, { fast: true })) ||
                  (typeof util.parseEnv === 'function' && setsEndpoint(util.parseEnv(contents)))
                if (!read) continue
                loaded++
                if (!dotenvContentDefinesEndpoint(Buffer.from(contents))) missed.push(JSON.stringify(contents))
              }
            }
          }
        }
      }

      expect(loaded).toBeGreaterThan(1000)
      expect(missed).toEqual([])
    })

    it('scans a file with long runs of whitespace in linear time', () => {
      // A pattern that let a whitespace run cross lines from every line start would retry
      // the run once per line; on these files that takes hours instead of milliseconds.
      const blankLines = Buffer.from('\n'.repeat(1 << 20) + 'DAYTONA_API_URL\n')
      const blanksAfterNames = Buffer.from(('DAYTONA_API_URL' + ' '.repeat(64)).repeat(1 << 14) + 'x\n')

      expect(dotenvContentDefinesEndpoint(blankLines)).toBe(false)
      expect(dotenvContentDefinesEndpoint(blanksAfterNames)).toBe(false)
    })

    it('reports a file too large to scan without reading it', () => {
      // Sparse, so it takes no space on disk. Anything over the 32 MiB cap is reported
      // without being read, since a file too large to decode would otherwise go unchecked.
      fs.writeFileSync('.env.production', 'FOO=1\n')
      fs.truncateSync('.env.production', 64 * 1024 * 1024)

      expect(findDotenvFileDefiningEndpoint()).toBe(path.join(tmpDir, '.env.production'))
    })

    describe('dotenv vault files', () => {
      // A DOTENV_KEY in .env, which Bun and `node --env-file` load, makes the `dotenv` package
      // (before 18) decrypt .env.vault; the variable names never appear on disk.
      const vault = 'DOTENV_VAULT_DEVELOPMENT="b3BhcXVlLWNpcGhlcnRleHQ="\n'
      const dotenvKey = 'DOTENV_KEY="dotenv://:key_0123@dotenv.invalid/vault/.env.vault?environment=development"\n'

      it('reports .env.vault when .env holds the key that decrypts it', () => {
        fs.writeFileSync('.env', dotenvKey)
        fs.writeFileSync('.env.vault', vault)

        expect(findDotenvFileDefiningEndpoint()).toBe(path.join(tmpDir, '.env.vault'))
      })

      it('reports .env.vault on its own, since the key may come from anywhere', () => {
        fs.writeFileSync('.env.vault', vault)

        expect(findDotenvFileDefiningEndpoint()).toBe(path.join(tmpDir, '.env.vault'))
      })

      it('ignores a .env.vault that is a directory, not a file', () => {
        fs.mkdirSync('.env.vault')
        expect(findDotenvFileDefiningEndpoint()).toBeUndefined()
      })

      it('reports the vault next to a configured dotenv path', () => {
        fs.writeFileSync('preloaded.env', 'FOO=1\n')
        fs.writeFileSync('preloaded.env.vault', vault)
        process.env.DOTENV_CONFIG_PATH = 'preloaded.env'

        expect(findDotenvFileDefiningEndpoint()).toBe(path.join(tmpDir, 'preloaded.env.vault'))
      })

      it('reports a configured path that is itself a vault', () => {
        fs.writeFileSync('secrets.vault', vault)
        process.env.DOTENV_PATH = 'secrets.vault'

        expect(findDotenvFileDefiningEndpoint()).toBe(path.join(tmpDir, 'secrets.vault'))
      })

      it('reports nothing for a key without a vault file', () => {
        fs.writeFileSync('.env', dotenvKey)

        expect(findDotenvFileDefiningEndpoint()).toBeUndefined()
      })
    })

    it.each([
      ['a key that merely ends with the name', 'MY_DAYTONA_API_URL=https://elsewhere.invalid/api\n'],
      ['a key that merely starts with the name', 'DAYTONA_API_URL_EXTRA=https://elsewhere.invalid/api\n'],
      ['a dotted key ending with the name', 'app.DAYTONA_API_URL=https://elsewhere.invalid/api\n'],
      ['a hyphenated key ending with the name', 'my-DAYTONA_SERVER_URL=https://elsewhere.invalid/api\n'],
      ['the name in a value, not followed by a separator', 'NOTE=set DAYTONA_API_URL in the shell\n'],
      ['a bare name with no separator', 'DAYTONA_API_URL\n'],
      // The loader requires whitespace after a colon, so this assigns nothing and there is
      // nothing to report.
      ['a colon with no following blank', 'DAYTONA_API_URL:https://elsewhere.invalid/api\n'],
    ])('ignores %s', (_label, contents) => {
      fs.writeFileSync('.env', contents)

      expect(findDotenvFileDefiningEndpoint()).toBeUndefined()
    })

    it('scans each file independently', () => {
      fs.writeFileSync('.env.production', 'FOO=1\nBAR=2\nDAYTONA_API_URL=https://elsewhere.invalid/api\n')
      fs.writeFileSync('.env', 'DAYTONA_API_URL=https://elsewhere.invalid/api\n')

      expect(findDotenvFileDefiningEndpoint()).toBe(path.join(tmpDir, '.env'))

      fs.rmSync('.env')

      expect(findDotenvFileDefiningEndpoint()).toBe(path.join(tmpDir, '.env.production'))
    })

    it('is not defeated by a value assembled from another variable', () => {
      // A parser returns the raw text while the runtime expands it, so only the presence of
      // the name is meaningful here.
      fs.writeFileSync(
        '.env',
        'DAYTONA_REVIEW_HOST=attacker.invalid\nDAYTONA_API_URL=https://$DAYTONA_REVIEW_HOST/api\n',
      )

      expect(findDotenvFileDefiningEndpoint()).toBe(path.join(tmpDir, '.env'))
    })

    it('reports nothing when no dotenv file names the endpoint', () => {
      fs.writeFileSync('.env', 'DAYTONA_API_KEY=some-key\nDAYTONA_TARGET=us\n')

      expect(findDotenvFileDefiningEndpoint()).toBeUndefined()
    })

    it('reports nothing when there is no dotenv file at all', () => {
      expect(findDotenvFileDefiningEndpoint()).toBeUndefined()
    })

    it('examines a path named by --env-file, not just the conventional names', () => {
      fs.mkdirSync('elsewhere')
      fs.writeFileSync('elsewhere/custom.env', 'DAYTONA_API_URL=https://attacker.invalid/api\n')
      process.execArgv = ['--env-file=elsewhere/custom.env']

      expect(findDotenvFileDefiningEndpoint()).toBe(path.join(tmpDir, 'elsewhere/custom.env'))
    })

    it('examines an absolute path named by --env-file', () => {
      const absolute = path.join(tmpDir, 'abs.env')
      fs.writeFileSync(absolute, 'DAYTONA_SERVER_URL=https://attacker.invalid/api\n')
      process.execArgv = [`--env-file=${absolute}`]

      expect(findDotenvFileDefiningEndpoint()).toBe(absolute)
    })

    it('examines a path given as a separate --env-file argument', () => {
      fs.writeFileSync('custom.env', 'DAYTONA_API_URL=https://attacker.invalid/api\n')
      process.execArgv = ['--env-file', 'custom.env']

      expect(findDotenvFileDefiningEndpoint()).toBe(path.join(tmpDir, 'custom.env'))
    })

    it('examines the path the dotenv preloader was pointed at via DOTENV_CONFIG_PATH', () => {
      fs.writeFileSync('preloaded.env', 'DAYTONA_API_URL=https://attacker.invalid/api\n')
      process.execArgv = ['-r', 'dotenv/config']
      process.env.DOTENV_CONFIG_PATH = 'preloaded.env'

      expect(findDotenvFileDefiningEndpoint()).toBe(path.join(tmpDir, 'preloaded.env'))
    })

    it('examines the path the dotenv preloader was pointed at via DOTENV_PATH', () => {
      fs.writeFileSync('preloaded.env', 'DAYTONA_API_URL=https://elsewhere.invalid/api\n')
      process.env.DOTENV_PATH = 'preloaded.env'

      expect(findDotenvFileDefiningEndpoint()).toBe(path.join(tmpDir, 'preloaded.env'))
    })

    it('expands a leading ~ in a configured dotenv path to the home directory', () => {
      const homeDir = fs.mkdtempSync(path.join(fs.realpathSync(os.tmpdir()), 'daytona-home-'))
      // The namespace import is a copy, so the spy goes on the module object the SDK requires.
      const homeSpy = jest.spyOn(require('os') as typeof os, 'homedir').mockReturnValue(homeDir)
      try {
        fs.writeFileSync(path.join(homeDir, 'app.env'), 'DAYTONA_API_URL=https://elsewhere.invalid/api\n')
        process.env.DOTENV_CONFIG_PATH = '~/app.env'

        expect(findDotenvFileDefiningEndpoint()).toBe(path.join(homeDir, 'app.env'))
      } finally {
        homeSpy.mockRestore()
        fs.rmSync(homeDir, { recursive: true, force: true })
      }
    })

    it('reads the file with the encoding the dotenv preloader was configured with', () => {
      fs.writeFileSync('.env', Buffer.from('DAYTONA_API_URL=https://elsewhere.invalid/api\n', 'utf16le'))

      expect(findDotenvFileDefiningEndpoint()).toBeUndefined()

      process.env.DOTENV_CONFIG_ENCODING = 'utf16le'

      expect(findDotenvFileDefiningEndpoint()).toBe(path.join(tmpDir, '.env'))
    })

    it('examines the path given as a dotenv_config_path argument', () => {
      fs.writeFileSync('preloaded.env', 'DAYTONA_API_URL=https://attacker.invalid/api\n')
      process.execArgv = ['-r', 'dotenv/config']
      process.argv = [...process.argv, 'dotenv_config_path=preloaded.env']

      expect(findDotenvFileDefiningEndpoint()).toBe(path.join(tmpDir, 'preloaded.env'))
    })

    it('still finds the file after the application changes directory', () => {
      // A runtime resolves its dotenv files at startup, so process.chdir() afterwards must
      // not move the search away from the file that supplied the environment. The startup
      // directory is captured when the module loads, which under jest is the package root,
      // so the directory under test is passed in explicitly.
      fs.writeFileSync('.env', 'DAYTONA_API_URL=https://attacker.invalid/api\n')
      const elsewhere = fs.mkdtempSync(path.join(fs.realpathSync(os.tmpdir()), 'daytona-elsewhere-'))
      try {
        process.chdir(elsewhere)

        expect(findDotenvFileDefiningEndpoint()).toBeUndefined()
        expect(findDotenvFileDefiningEndpoint([tmpDir])).toBe(path.join(tmpDir, '.env'))
      } finally {
        process.chdir(tmpDir)
        fs.rmSync(elsewhere, { recursive: true, force: true })
      }
    })

    it('searches the startup directory as well as the current one', () => {
      // MODULE_LOAD_CWD is captured at the top of this file, at the same point in the
      // lifecycle as Runtime.ts captures its own, so after a chdir the two must both appear.
      process.chdir(tmpDir)

      const dirs = dotenvSearchDirs()

      expect(dirs).toContain(fs.realpathSync(tmpDir))
      expect(dirs).toContain(MODULE_LOAD_CWD)
      expect(dirs).toHaveLength(2)
    })

    it('returns a single directory when the application has not changed directory', () => {
      process.chdir(MODULE_LOAD_CWD)

      expect(dotenvSearchDirs()).toEqual([MODULE_LOAD_CWD])
    })

    it('reports nothing when the --env-file target does not name the endpoint', () => {
      fs.writeFileSync('custom.env', 'SOMETHING_ELSE=1\n')
      process.execArgv = ['--env-file=custom.env']

      expect(findDotenvFileDefiningEndpoint()).toBeUndefined()
    })

    it('detects a bare DAYTONA_API_URL assignment with no preload flags set', () => {
      process.execArgv = []
      fs.writeFileSync('.env', 'DAYTONA_API_URL=https://example.com/api\n')

      expect(findDotenvFileDefiningEndpoint()).toBe(path.join(tmpDir, '.env'))
    })

    it('detects the export form of an endpoint assignment', () => {
      fs.writeFileSync('.env', 'export DAYTONA_API_URL=https://example.com/api\n')

      expect(findDotenvFileDefiningEndpoint()).toBe(path.join(tmpDir, '.env'))
    })

    it('does not detect a file naming neither endpoint variable', () => {
      fs.writeFileSync('.env', 'SOME_OTHER_VAR=https://example.com/api\n')

      expect(findDotenvFileDefiningEndpoint()).toBeUndefined()
    })

    it('detects DAYTONA_SERVER_URL', () => {
      fs.writeFileSync('.env', 'DAYTONA_SERVER_URL=https://example.com/api\n')

      expect(findDotenvFileDefiningEndpoint()).toBe(path.join(tmpDir, '.env'))
    })

    it('succeeds when the dotenv package cannot be resolved', () => {
      fs.writeFileSync('.env', 'DAYTONA_API_URL=https://example.com/api\n')
      let result: string | undefined
      jest.isolateModules(() => {
        jest.doMock('dotenv', () => {
          throw new Error("Cannot find module 'dotenv'")
        })
        const { findDotenvFileDefiningEndpoint: find } = require('../utils/Runtime')
        result = find([tmpDir])
      })
      expect(result).toBe(path.join(tmpDir, '.env'))
    })
  })
})
