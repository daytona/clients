/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { execFileSync } from 'child_process'
import * as path from 'path'

const sdkRoot = path.resolve(__dirname, '..', '..')
const hook = process.env.TYPEDOC_CUSTOM_HOOK || path.join(sdkRoot, 'hooks', 'typedoc-custom.mjs')

const render = `
import { readFileSync } from 'node:fs'
import { pathToFileURL } from 'node:url'
import { MarkdownPageEvent } from 'typedoc-plugin-markdown'

// The hook path is selected at runtime for baseline mutation checks.
const { load } = await import(pathToFileURL(process.argv[1]).href)
let onPageEnd
load({
  converter: { on() {} },
  renderer: {
    markdownHooks: { on() {} },
    on(event, callback) {
      if (event === MarkdownPageEvent.END) onPageEnd = callback
    },
  },
})
const page = { filename: '/reference/Example.md', contents: readFileSync(0, 'utf8') }
onPageEnd(page)
process.stdout.write(page.contents)
`

const constructors = `### Extends

- \`BaseOptions\`

### Constructors

#### new ExampleOptions()

\`\`\`ts
new ExampleOptions(): ExampleOptions;
\`\`\`

Constructs a configured client.`

const methods = `### Methods

#### send()

\`\`\`ts
send(): void;
\`\`\`

Sends a request.`

it.each([
  { name: 'one-line paragraph', paragraphs: ['Configures a client.'], includeSections: false },
  {
    name: 'wrapped paragraph',
    paragraphs: ['Configures a client with\noptional settings.'],
    includeSections: false,
  },
  {
    name: 'multiple paragraphs',
    paragraphs: ['Configures a client.', 'Keep credentials on a trusted host\nwhen provisioning resources.'],
    includeSections: false,
  },
  {
    name: 'a fenced shell comment',
    paragraphs: ['Install the client.', '```bash\n# install it\nnpm i foo\n```'],
    includeSections: false,
  },
  {
    name: 'heading-like lines in a longer tilde fence followed by sections',
    paragraphs: ['Read the example.', '~~~~md\n## Example\n~~~\n**Notes**:\n~~~~', 'Then configure the client.'],
    includeSections: true,
  },
  { name: 'one paragraph followed by sections', paragraphs: ['Configures a client.'], includeSections: true },
  {
    name: 'multiple paragraphs followed by sections',
    paragraphs: ['Configures a client.', 'Keep credentials on a trusted host\nwhen provisioning resources.'],
    includeSections: true,
  },
])('keeps $name before Properties and separates the next heading', ({ paragraphs, includeSections }) => {
  const markdown = `## ExampleOptions

${paragraphs.join('\n\n')}

${includeSections ? constructors + '\n\n' : ''}### Properties

#### value

\`\`\`ts
value: string;
\`\`\`

The configured value.

${includeSections ? methods + '\n\n' : ''}## NextSection

The next reference section.
`
  const output = execFileSync(process.execPath, ['--input-type=module', '-e', render, hook], {
    cwd: sdkRoot,
    input: markdown,
    encoding: 'utf8',
  })
  const orderedMarkers = [
    ...paragraphs,
    '**Properties**:',
    '- `value`',
    ...(includeSections
      ? [
          '**Extends:**',
          '`BaseOptions`',
          '### Constructors',
          'Constructs a configured client.',
          '### Methods',
          'Sends a request.',
        ]
      : []),
    '## NextSection',
  ]

  let previousOffset = -1
  for (const marker of orderedMarkers) {
    expect(output).toContain(marker)
    const offset = output.indexOf(marker)
    expect(offset).toBeGreaterThan(previousOffset)
    previousOffset = offset
  }
  expect(output).toMatch(/\n\n## NextSection\n/)
})
