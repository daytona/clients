/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';

const mapping = JSON.parse(readFileSync(new URL('../mapping/mapping.json', import.meta.url), 'utf8'));
const guide = readFileSync(new URL('../MIGRATION.md', import.meta.url), 'utf8');

for (const language of ['py', 'ts']) {
  for (const id of ['sandbox.downloadUrl', 'sandbox.uploadUrl']) {
    test(`${language} ${id} guidance distinguishes permanent and bounded links`, () => {
      // Given: a v0 file-URL call whose TTL may be outside v2's range.
      const entry = mapping.suggestions.find((candidate) => candidate.id === id);
      assert.ok(entry);
      // When: the customer reads the mapped guidance and its generated guide row.
      const notes = entry.notes[language].join(' ');
      const row = guide.split('\n').find((line) => line.startsWith(`| \`sandbox.${entry.v0[language]}(`));
      assert.ok(row);
      // Then: neither permanent links nor the seven-day ceiling is lost.
      for (const text of [notes, row]) {
        assert.match(text, /<=\s*0/);
        assert.match(text, /never.expir/i);
        assert.match(text, /1\s+to\s+604800/);
        assert.match(text, /7.days/);
      }
    });
  }

  test(`${language} auto-delete guidance translates each 0.x value instead of only saying none`, () => {
    // Given: the v0 auto-delete setter, which has no single v2 call.
    const entry = mapping.suggestions.find((candidate) => candidate.id === 'sandbox.setAutoDeleteInterval');
    assert.ok(entry);
    assert.equal(entry.v2[language], null);
    // When: the customer reads its notes and its generated guide row.
    const notes = entry.notes[language].join(' ');
    const row = guide.split('\n').find((line) => line.startsWith(`| \`sandbox.${entry.v0[language]}(`));
    assert.ok(row);
    // Then: the gap is deliberate, every interval value has a translation, and
    // the notes warn against the wall-clock stop as the replacement.
    for (const text of [notes, row]) {
      assert.match(text, /by design/);
      assert.match(text, /Interval 0 .*delete/);
      assert.match(text, /Interval -1 .*nothing to set/);
      assert.match(text, language === 'py' ? /wait\(until="stopped"/ : /wait\(\{ until: 'stopped'/);
      assert.match(text, /does not move while the sandbox is stopped/);
      assert.match(text, /ignores activity and stops a sandbox in use/);
      assert.match(text, /delete:sandboxes/);
    }
  });

  test(`${language} auto-stop and create guidance carry the lifecycle translation`, () => {
    // Given: the setter and the create a 0.x lifecycle setting arrives through.
    const autostop = mapping.suggestions.find((candidate) => candidate.id === 'sandbox.setAutostopInterval');
    const create = mapping.suggestions.find((candidate) => candidate.id === 'client.create');
    assert.ok(autostop && create);
    // When / Then: auto-stop names the one idle action and points at auto-delete.
    assert.match(autostop.notes[language].join(' '), language === 'py' ? /set_auto_delete_interval/ : /setAutoDeleteInterval/);
    // And: create names each 0.x setting and the v2 defaults that replace the 0.x ones.
    const notes = create.notes[language].join(' ');
    const names = language === 'py'
      ? ['auto_stop_interval', 'auto_pause_interval', 'auto_delete_interval', 'auto_archive_interval', 'ephemeral=True', 'ttl_minutes', 'lifecycle_policy']
      : ['autoStopInterval', 'autoPauseInterval', 'autoDeleteInterval', 'autoArchiveInterval', 'ephemeral: true', 'ttlMinutes', 'lifecyclePolicy'];
    for (const name of names) assert.ok(notes.includes(name), name);
    assert.match(notes, /cannot be turned off/);
    assert.match(notes, /300 seconds/);
    assert.match(notes, /15 idle minutes/);
  });

  test(`${language} Dockerfile and GPU creates carry the lifecycle translation too`, () => {
    // Given: the create variants, whose notes replace the plain create's in a comment.
    const create = mapping.suggestions.find((candidate) => candidate.id === 'client.create');
    assert.ok(create);
    const policy = language === 'py' ? 'lifecycle_policy' : 'lifecyclePolicy';
    for (const [name, notes] of [['dockerfileImage', create.dockerfileImage.notes[language]], ['gpu', create.gpu.notes[language]]]) {
      const text = notes.join(' ');
      // Then: each names the lifecycle policy and the 300-second default timeout.
      assert.ok(text.includes(policy), `${name}: no lifecycle translation`);
      assert.match(text, /cannot be turned off/, name);
      assert.match(text, /300 seconds/, name);
    }
    // And: the GPU form translates auto-stop to the only action a GPU sandbox takes.
    const gpu = create.gpu.notes[language].join(' ');
    assert.match(gpu, /delete as the only action/);
    assert.match(gpu, language === 'py' ? /"on_idle_timeout": "delete"/ : /onIdleTimeout: 'delete'/);
    assert.doesNotMatch(gpu, language === 'py' ? /"on_idle_timeout": "stop"/ : /onIdleTimeout: 'stop'/);
    assert.ok(gpu.includes(language === 'py' ? 'auto_pause_interval' : 'autoPauseInterval'), 'GPU: auto-pause has a translation');
    assert.match(gpu, /no idle timeout unless the project does/);
    assert.match(gpu, /always ephemeral and its idle action is already/);
    assert.match(gpu, /use 15 \* 60/);
    // And: every form gives the idle deadline an idle delete needs, and minutes become seconds.
    for (const notes of [create.notes[language], create.dockerfileImage.notes[language], create.gpu.notes[language]]) {
      const text = notes.join(' ');
      assert.ok(text.includes(language === 'py' ? '"idle_expiry_seconds": -1' : 'idleExpirySeconds: -1'), 'auto-stop 0 translation');
      assert.match(text, language === 'py' ? /ttl_minutes=0 .*no equivalent/ : /ttlMinutes: 0 .*no equivalent/);
      assert.match(text, language === 'py' ? /"timeout_seconds": N \* 60/ : /timeoutSeconds: N \* 60/);
    }
    for (const notes of [create.notes[language], create.dockerfileImage.notes[language]]) {
      assert.match(notes.join(' '), /\(15 \* 60, the 0\.x default/);
    }
  });

  test(`${language} commit guidance identifies the result-field migration`, () => {
    // Given: a consumer of the v0 commit result, not only its arguments.
    const entry = mapping.suggestions.find((candidate) => candidate.id === 'sandbox.git.commit');
    assert.ok(entry);
    // When: reading the migration notes and the generated guide.
    const notes = entry.notes[language].join(' ');
    const rows = guide.split('\n').filter((line) => line.startsWith('| `sandbox.git.commit('));
    // Then: the old result accessor cannot be mistaken for the v2 accessor.
    for (const text of [notes, ...rows]) {
      assert.match(text, /\.sha\b.*\.hash\b/);
    }
    assert.equal(rows.length, 2);
  });
}

test('the guide translates every 0.x lifecycle setting and gives the stop-then-delete patterns', () => {
  // Given: the generated guide's lifecycle section, which the notes refer to.
  const start = guide.indexOf('<a id="lifecycle"></a>');
  assert.ok(start >= 0);
  const section = guide.slice(start, guide.indexOf('\n## ', start));
  // Then: each 0.x setting has a row.
  for (const setting of ['`auto_stop_interval=N`', '`auto_stop_interval=0`', '`auto_stop_interval` not passed', '`auto_pause_interval=N`',
    '`ephemeral=True`', '`auto_delete_interval=-1`', '`auto_delete_interval=Y`', '`auto_archive_interval`', '`ttl_minutes=N`']) {
    assert.ok(section.includes(setting), setting);
  }
  // And: the stop-then-delete chain is deliberate, with five numbered patterns.
  assert.match(section, /by design/);
  for (const pattern of ['1. **Delete when idle.**', '2. **Stop when idle, delete on the lifetime timeout.**',
    '3. **Stop when idle, delete from a scheduled job.**', '4. **Switch to delete after the stop.**', '5. **Keep-alive from your code.**']) {
    assert.ok(section.includes(pattern), pattern);
  }
  // And: the scheduled job uses the search the SDK has, and the wall-clock stop is
  // only offered with a keep-alive or for work of a known length.
  assert.match(section, /search_iter\(labels=labels, states="stopped", last_activity_end_at=cutoff\)/);
  assert.match(section, /lifetime\s+timeout ignores activity/);
});

test('direct suggestions carry no notes, because direct comments never print them', () => {
  // Given: every mapped suggestion.
  // When: selecting the rows rendered without their notes.
  const noted = mapping.suggestions.filter((entry) => entry.category === 'direct' && (entry.notes.py.length || entry.notes.ts.length));
  // Then: a caveat requires the differs category, so the comment shows it.
  assert.deepEqual(noted.map((entry) => entry.id), []);
});

test('the root close() is never suggested as a v2-namespace close', () => {
  // Given: 2.x closes both namespace clients through the root close().
  // When / Then: no row maps close onto {client}.v2.close().
  assert.equal(mapping.suggestions.some((entry) => entry.receiver === 'client' && (entry.v0.py === 'close' || entry.v0.ts === 'close')), false);
});

// SDK 2.x reads a wait budget above the timer maximum (2,147,483.647 s, about
// 24.8 days) as no deadline, so a 0.x fork that waited without a deadline maps
// to a budget above it rather than to a finite one.
const TIMER_MAXIMUM_SECONDS = 2_147_483.647;
// Every fork row and language that must carry the suggestion. The client rows
// are TypeScript-only: the 0.x Python client had no fork (its v0.py is null),
// so they have no Python form.
const FORK_ROWS = [
  ['sandbox.fork', ['py', 'ts']],
  ['sandbox._experimental_fork', ['py', 'ts']],
  ['client.fork', ['ts']],
  ['client._experimental_fork', ['ts']],
];
for (const [id, languages] of FORK_ROWS) {
  for (const language of languages) {
    test(`${language} ${id} keeps a 0.x unbounded wait unbounded`, () => {
      // Given: the fork suggestion and its notes, which must exist.
      const entry = mapping.suggestions.find((candidate) => candidate.id === id);
      assert.ok(entry, `missing mapping row ${id}`);
      const suggestion = entry.v2[language];
      assert.equal(typeof suggestion, 'string', `missing ${language} suggestion for ${id}`);
      const notes = entry.notes[language].join(' ');
      // When: reading the budget it passes for a 0.x timeout of 0.
      const budget = /\b(\d+) \* 86_400\b/.exec(suggestion);
      // Then: it is above the timer maximum, and the notes give that reason.
      assert.ok(budget, suggestion);
      assert.ok(Number(budget[1]) * 86_400 > TIMER_MAXIMUM_SECONDS);
      assert.match(notes, /above about 24\.8 days \(the timer maximum\) as no deadline/);
      assert.doesNotMatch(notes, /one-hour|no unbounded fork wait/);
    });
  }
}

test('every filesystem row says v2 sandbox paths are absolute, in the same words for both tools', () => {
  // Given: the 0.x filesystem rows, whose relative paths v2 refuses.
  const rows = mapping.suggestions.filter((entry) => entry.receiver === 'sandbox.fs');
  assert.ok(rows.length > 0);
  // When / Then: each language's notes carry the one shared note, and the guide shows it.
  const note = 'v2 takes only absolute sandbox paths (starting with /) and refuses a relative one before any request; v0 resolved a relative path against the sandbox working directory';
  for (const entry of rows) {
    for (const language of ['py', 'ts']) assert.ok(entry.notes[language].includes(note), `${entry.id} ${language}`);
  }
  assert.ok(mapping.receivers['sandbox.fs'].notes.includes(`Python and TypeScript: ${note}`));
  const section = guide.slice(guide.indexOf('<a id="sandbox-fs"></a>'), guide.indexOf('<a id="sandbox-git"></a>'));
  assert.ok(section.includes(note));
});

test('the Dockerfile-image forms name the 0.x call they replace', () => {
  // Given: rows with a form for a create that passes a 0.x Dockerfile image.
  const rows = mapping.suggestions.filter((entry) => entry.dockerfileImage !== undefined);
  assert.deepEqual(rows.map((entry) => entry.id).sort(), ['client.create', 'client.snapshot.create']);
  for (const entry of rows) {
    for (const language of ['py', 'ts']) {
      const { type, method } = mapping.dockerfileImage[language];
      // Then: each builds from a context and its notes name the 0.x call.
      assert.match(entry.dockerfileImage.v2[language], language === 'py' ? /\.build_from_context\(/ : /\.buildFromContext\(/);
      assert.ok(entry.dockerfileImage.notes[language].some((note) => note.includes(`${type}.${method}(path)`)));
      // And: the guide's row for this call and language shows that form.
      const receiver = entry.receiver === 'client' ? 'client' : 'client.snapshot';
      const row = guide.split('\n').find((line) => line.startsWith(`| \`${receiver}.${entry.v0[language]}(...)\` with \`${type}.${method}(...)\``));
      assert.ok(row, `${entry.id} ${language}: no guide row`);
      assert.ok(row.includes(entry.dockerfileImage.v2[language].replace(/\?/g, '')), `${entry.id} ${language}: guide row lacks the form`);
    }
  }
});

test('the GPU create forms carry the GPU arguments and the guide shows them', () => {
  // Given: the one row with a form for a create whose resources ask for GPUs.
  const rows = mapping.suggestions.filter((entry) => entry.gpu !== undefined);
  assert.deepEqual(rows.map((entry) => entry.id), ['client.create']);
  const [entry] = rows;
  for (const language of ['py', 'ts']) {
    const { count, type } = mapping.gpu[language];
    // Then: the form is the GPU create, with the count and the type as optional arguments by their 0.x names.
    assert.match(entry.gpu.v2[language], language === 'py' ? /\.create_gpu\(/ : /\.createGpu\(/);
    assert.match(entry.gpu.v2[language], new RegExp(`\\[\\[${count}@\\d+\\|`));
    assert.match(entry.gpu.v2[language], new RegExp(`\\[\\[${type}@\\d+\\|`));
    // And: the notes say v2 type names are lowercase, and the guide's row shows the form.
    assert.ok(entry.gpu.notes[language].some((note) => note.includes('lowercase')), language);
    const row = guide.split('\n').find((line) => line.startsWith(`| \`client.${entry.v0[language]}(...)\` with \``) && line.includes(language === 'py' ? '.v2.create_gpu(' : '.v2.createGpu('));
    assert.ok(row, `${language}: no guide row`);
    // And: the row says string type names either version knows are lowercased and unknown ones kept.
    const quote = (text) => (language === 'py' ? JSON.stringify(text) : `'${text}'`);
    assert.ok(row.includes(`${quote('GB10')} becomes ${quote('gb10')}`), `${language}: no string-name rule`);
    assert.ok(row.includes('a type name string neither version knows is passed as written'), language);
    // And: the condition names the zero forms that keep the plain create, not only a literal 0.
    assert.match(row, /numeric literal zero such as 0, 0\.0 or -0/, language);
    // And: the row carries the note for a count that is not a literal and the Dockerfile-image build step.
    assert.ok(row.includes(mapping.gpu[language].countAsWritten), `${language}: no count note`);
    assert.ok(row.includes(language === 'py' ? '.v2.images.build_from_context(' : '.v2.images.buildFromContext('), `${language}: no Dockerfile build step`);
    // And: each Dockerfile-only note names its condition, since the row also covers creates without one.
    const dockerfile = mapping.dockerfileImage[language];
    for (const note of entry.gpu.dockerfileNotes[language]) {
      assert.ok(row.includes(`when ${dockerfile.parameter} is also ${dockerfile.type}.${dockerfile.method}(...): ${note.replaceAll('|', '\\|')}`), `${language}: unconditional ${note}`);
    }
  }
  // And: the 2.x types are lowercase and the 0.x ones uppercase, keyed by the same member names.
  for (const [name, value] of Object.entries(mapping.gpu.v2Types)) assert.equal(value, value.toLowerCase(), name);
  for (const [name, value] of Object.entries(mapping.gpu.v0Types)) assert.equal(value, value.toUpperCase(), name);
  assert.ok(Object.keys(mapping.gpu.v2Types).some((name) => Object.hasOwn(mapping.gpu.v0Types, name)));
  // And: a member both majors name has the same value, uppercase in 0.x and lowercase in 2.x.
  for (const [name, value] of Object.entries(mapping.gpu.v2Types)) {
    if (Object.hasOwn(mapping.gpu.v0Types, name)) assert.equal(value, mapping.gpu.v0Types[name].toLowerCase(), name);
  }
});
