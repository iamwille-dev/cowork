import assert from 'node:assert/strict';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';

const task = { ID: 'a'.repeat(48), Title: 'Build a Next.js page', Brief: 'Render the home page.', Repository: '', UI: true };

test('Next.js source generation recovers from a timeout and validates the resulting source', async (t) => {
  const state = await mkdtemp(join(tmpdir(), 'cowork-next-project-test-'));
  t.after(() => rm(state, { recursive: true, force: true }));
  const previous = process.env.COWORK_STATE_DIR;
  process.env.COWORK_STATE_DIR = state;
  t.after(() => {
    if (previous === undefined) delete process.env.COWORK_STATE_DIR;
    else process.env.COWORK_STATE_DIR = previous;
  });
  const { implementationAgent } = await import('./implementation-agent.ts');
  const { generateNextProject } = await import('./next-project.ts');
  const home = { path: './src/app/page.jsx', content: 'export default function Home() { return <main>Home</main>; }' };
  const replies = [
    { finishReason: 'aborted', text: '' },
    { finishReason: 'stop', text: ['Here are the files.', '```json', JSON.stringify({ files: [home] }), '```'].join('\n') },
  ];
  const systems: string[] = [];
  const generate = t.mock.method(implementationAgent, 'generate', async (_prompt: unknown, options: { system: string }) => {
    systems.push(options.system);
    return replies.shift();
  });
  const files = await generateNextProject(task, 'Build the page.', AbortSignal.timeout(5_000));
  assert.deepEqual(files.map(({ path }) => path), ['app/page.jsx', 'app/layout.jsx']);
  assert.equal(files[0].content, home.content);
  assert.equal(generate.mock.callCount(), 2);
  assert.match(systems[1], /The model ran out of time/);

  generate.mock.resetCalls();
  generate.mock.mockImplementation(async () => ({ finishReason: 'length', text: JSON.stringify({ files: [home] }) }));
  assert.deepEqual(await generateNextProject(task, 'Build the page.', AbortSignal.timeout(5_000)), files);
  assert.equal(generate.mock.callCount(), 1);

  generate.mock.resetCalls();
  generate.mock.mockImplementation(async () => ({
    finishReason: 'stop',
    text: JSON.stringify({ files: [home, { path: 'app/../private.js', content: '' }] }),
  }));
  await assert.rejects(generateNextProject(task, 'Build the page.', AbortSignal.timeout(5_000)),
    /Next.js source generation failed after retrying.*unsupported path/);
  assert.equal(generate.mock.callCount(), 2);
});
