import assert from 'node:assert/strict';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import type { ProcessInputArgs, ProcessOutputStreamArgs } from '@mastra/core/processors';
import { MockLanguageModelV4 } from 'ai/test';
import { agentRequestClassifier } from './classifiers/agent-request.ts';
import { languageDetector } from './guardrails/language.ts';
import { promptInjection } from './guardrails/prompt-injection.ts';
import { systemPromptScrubber } from './guardrails/system-prompt.ts';
import { moderation } from './processors/moderation.ts';

test('a Social Media agent can answer an event question using the signed-in chat Drive grant', async (t) => {
  const state = await mkdtemp(join(tmpdir(), 'cowork-chat-drive-'));
  process.env.COWORK_STATE_DIR = state;
  process.env.OPENROUTER_API_KEY = 'test-key';
  t.after(() => rm(state, { recursive: true, force: true }));

  const { respond } = await import('./cowork.ts');
  const { agents } = await import('./agents/index.ts');
  const question = 'Where was FMFF held this year? And what dates?';
  t.mock.method(agentRequestClassifier, 'decide', async ({ state }: { state: unknown }) => {
    assert.deepEqual(state, { message: question, history: [] });
    return { answers: { role: { type: 'choice', choice: 'shared' } } };
  });
  const input = async ({ messages }: ProcessInputArgs) => messages;
  t.mock.method(languageDetector, 'processInput', input);
  t.mock.method(promptInjection, 'processInput', input);
  t.mock.method(moderation, 'processInput', input);
  const output = async ({ part }: ProcessOutputStreamArgs) => part;
  t.mock.method(moderation, 'processOutputStream', output);
  t.mock.method(systemPromptScrubber, 'processOutputStream', output);

  const id = 'a'.repeat(48);
  const document = 'FMFF event notes.md';
  const facts = 'FMFF took place in Saskatoon on November 6–8.';
  const lookup = t.mock.method(globalThis, 'fetch', async (url: string, options: RequestInit) => {
    assert.equal(new Headers(options.headers).get('X-Cowork-Drive'), 'test-drive-grant');
    const fields = JSON.parse(String(options.body));
    if (url === 'http://127.0.0.1:4000/internal/drive/list') {
      assert.deepEqual(fields, { Area: 'all', Query: 'FMFF' });
      return Response.json({ items: [{ ID: id, Name: document, Kind: 'file' }] });
    }
    assert.equal(url, 'http://127.0.0.1:4000/internal/drive/read');
    assert.deepEqual(fields, { ID: id });
    return Response.json({ item: { ID: id, Name: document }, text: facts });
  });
  const reply = `${facts} Source: ${document}`;
  const usage = {
    inputTokens: { total: 1, noCache: 1, cacheRead: undefined, cacheWrite: undefined },
    outputTokens: { total: 1, text: 1, reasoning: undefined },
  };
  const model = new MockLanguageModelV4({ doGenerate: async ({ prompt, tools }) => {
    const context = JSON.stringify(prompt);
    assert.match(context, /Answer general questions/);
    assert.match(context, /search Drive even if the participant did not mention it/);
    assert.ok(tools?.some((tool) => tool.name === 'searchDrive'));
    if (!context.includes(document)) return {
      content: [{ type: 'tool-call', toolCallId: 'search', toolName: 'searchDrive', input: JSON.stringify({ query: 'FMFF' }) }],
      finishReason: { unified: 'tool-calls', raw: undefined }, usage, warnings: [],
    };
    if (!context.includes(facts)) return {
      content: [{ type: 'tool-call', toolCallId: 'read', toolName: 'readDriveFile', input: JSON.stringify({ id }) }],
      finishReason: { unified: 'tool-calls', raw: undefined }, usage, warnings: [],
    };
    return {
      content: [{ type: 'text', text: reply }],
      finishReason: { unified: 'stop', raw: undefined }, usage, warnings: [],
    };
  } });
  const agent = agents['Social Media'];
  const previousModel = agent.model;
  agent.model = model;
  t.after(() => { agent.model = previousModel; });

  const result = await respond({
    Role: 'Social Media', AgentName: 'Anna', TimeZone: 'America/Regina', WorkspaceID: 'test-workspace',
    ThreadID: 'test-thread', DriveGrant: 'test-drive-grant',
    Messages: [{ Text: question, Author: 'William', SenderID: 'member', At: '2026-11-29T18:50:00Z' }],
  }, 'test-session');
  assert.equal(result.Reply, reply);
  assert.equal(lookup.mock.callCount(), 2);
});
