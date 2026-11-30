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
import { requireToolApproval } from './approvals.ts';

test('always approvals match the tool and connected account', async () => {
  const policy = requireToolApproval([{ Tool: 'gmail_read', Scope: 'connection:primary' }]);
  assert.equal(await policy({ toolName: 'gmail_read', args: { connection_id: 'primary' } }), false);
  assert.equal(await policy({ toolName: 'gmail_read', args: { connection_id: 'other' } }), true);
  assert.equal(await policy({ toolName: 'gmail_search', args: { connection_id: 'primary' } }), true);
});

test('web chat pauses Drive tools, resumes decisions, and reuses only always approvals', async (t) => {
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
    if (context.includes('The participant declined this tool call')) return {
      content: [{ type: 'text', text: 'I skipped the Drive search.' }],
      finishReason: { unified: 'stop', raw: undefined }, usage, warnings: [],
    };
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

  const turn = {
    Role: 'Social Media', AgentName: 'Anna', TimeZone: 'America/Regina', WorkspaceID: 'test-workspace',
    ThreadID: 'test-thread', DriveGrant: 'test-drive-grant',
    Messages: [{ Text: question, Author: 'William', SenderID: 'member', At: '2026-11-29T18:50:00Z' }],
  };
  const resume = (approval: { RunID: string; ToolCallID: string; Tool: string }, declined = false) => ({
    RunID: approval.RunID, ToolCallID: approval.ToolCallID, Tool: approval.Tool, Declined: declined,
  });
  const initial = await respond({ ...turn, DriveGrant: 'expired-drive-grant' }, 'test-session');
  const search = initial.ApprovalRequests?.[0];
  assert.ok(search && search.Tool === 'searchDrive');
  assert.equal(lookup.mock.callCount(), 0);

  const next = await respond({ ...turn, Resume: resume(search) }, 'test-session');
  const read = next.ApprovalRequests?.[0];
  assert.ok(read && read.Tool === 'readDriveFile');
  assert.equal(lookup.mock.callCount(), 1);

  const toolGrants = [{ Tool: read.Tool, Scope: read.Scope }];
  const result = await respond({ ...turn, ToolGrants: toolGrants, Resume: resume(read) }, 'test-session');
  assert.equal(result.Reply, reply);
  assert.equal(lookup.mock.callCount(), 2);
  assert.equal(result.ApprovalRequests, undefined);

  const laterTurn = { ...turn, ToolGrants: toolGrants };
  const later = await respond(laterTurn, 'test-session');
  const laterSearch = later.ApprovalRequests?.[0];
  assert.ok(laterSearch && laterSearch.Tool === 'searchDrive');
  const done = await respond({ ...laterTurn, Resume: resume(laterSearch) }, 'test-session');
  assert.equal(done.Reply, reply);
  assert.equal(done.ApprovalRequests, undefined);
  assert.equal(lookup.mock.callCount(), 4);

  const declined = (await respond(laterTurn, 'test-session')).ApprovalRequests?.[0];
  assert.ok(declined);
  const skipped = await respond({ ...laterTurn, Resume: resume(declined, true) }, 'test-session');
  assert.equal(skipped.Reply, 'I skipped the Drive search.');
  assert.equal(lookup.mock.callCount(), 4);
});
