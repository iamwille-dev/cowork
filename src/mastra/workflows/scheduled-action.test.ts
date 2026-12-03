import assert from 'node:assert/strict';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { setTimeout } from 'node:timers/promises';
import { Mastra } from '@mastra/core';
import { RequestContext } from '@mastra/core/request-context';
import { LibSQLStore } from '@mastra/libsql';
import { scheduleAction, listScheduledActions, manageScheduledAction } from '../tools/scheduled-actions.ts';

test('conversation schedules survive restart and deliver each occurrence through the worker', { timeout: 20_000 }, async (t) => {
  const state = await mkdtemp(join(tmpdir(), 'cowork-schedules-'));
  t.after(() => rm(state, { recursive: true, force: true }));
  process.env.COWORK_STATE_DIR = state;
  const { scheduledActionWorkflow } = await import('./scheduled-action.ts');
  const workspace = 'a'.repeat(48);
  const open = () => {
    const storage = new LibSQLStore({ id: 'test', url: `file:${state}/schedules.db` });
    const mastra = new Mastra({ workflows: { scheduledActionWorkflow }, storage, scheduler: { tickIntervalMs: 100 } });
    return { storage, mastra };
  };
  const context = (mastra: Mastra, member = 'requester') => {
    const requestContext = new RequestContext();
    requestContext.setRaw('conversationSchedule', {
      schedules: mastra.schedules, workspace, scope: ['web', 'conversation-1', member], timeZone: 'America/Regina',
      authorize: async (data: Record<string, unknown>) => {
        assert.equal(data.Kind, 'message');
        assert.equal(data.Text, 'Reminder.');
        return Response.json({ token: 'signed-schedule' });
      },
    });
    return { requestContext };
  };

  const first = open();
  await first.mastra.startWorkers();
  try {
    const created = await scheduleAction.execute!({
      action: { kind: 'message', text: 'Reminder.' }, when: { everyMinutes: 5 },
    }, context(first.mastra));
    assert.ok(created && 'id' in created, JSON.stringify(created));
    assert.equal(created.timeZone, 'America/Regina');
    const difference = Date.parse(created.nextRun!) - Date.now();
    assert.ok(difference >= 295_000 && difference <= 300_000, `first fire is in ${difference} ms`);
    const other = await listScheduledActions.execute!({}, context(first.mastra, 'different-requester'));
    assert.deepEqual(other, { schedules: [] });
    const denied = await manageScheduledAction.execute!({
      id: created.id, action: 'cancel',
    }, context(first.mastra, 'different-requester'));
    assert.deepEqual(denied, { error: 'Schedule not found in this conversation.' });

    const paused = await manageScheduledAction.execute!({ id: created.id, action: 'pause' }, context(first.mastra));
    assert.ok(paused && 'status' in paused);
    assert.equal(paused.status, 'paused');

    // Shorten the test cadence while exercising the same persisted workflow and delivery.
    await first.mastra.schedules.update(created.id, { cron: '*/1 * * * * *' });
    const runIds = new Set<string>();
    t.mock.method(globalThis, 'fetch', async (url: string, options: RequestInit) => {
      assert.equal(url, 'http://127.0.0.1:4000/internal/schedule-fire');
      assert.equal(new Headers(options.headers).get('Authorization'), 'Bearer signed-schedule');
      const event = JSON.parse(String(options.body)) as { ID: string; RunID: string };
      assert.equal(event.ID, created.id);
      assert.ok(!runIds.has(event.RunID), 'occurrences have distinct run IDs');
      runIds.add(event.RunID);
      return new Response(null, { status: 204 });
    });
    await first.mastra.stopWorkers();
    await first.storage.close();

    const restarted = open();
    await restarted.mastra.startWorkers();
    try {
      const resumed = await manageScheduledAction.execute!({ id: created.id, action: 'resume' }, context(restarted.mastra));
      assert.ok(resumed && 'status' in resumed);
      assert.equal(resumed.status, 'active');
      const deadline = Date.now() + 9_000;
      while (runIds.size < 2 && Date.now() < deadline) await setTimeout(100);
      assert.ok(runIds.size >= 2, 'the restarted worker delivered recurring messages');
      const canceled = await manageScheduledAction.execute!({ id: created.id, action: 'cancel' }, context(restarted.mastra));
      assert.deepEqual(canceled, { id: created.id, status: 'canceled' });
      assert.deepEqual(await listScheduledActions.execute!({}, context(restarted.mastra)), { schedules: [] });
    } finally {
      await restarted.mastra.stopWorkers();
      await restarted.storage.close();
    }
  } finally {
    await first.mastra.stopWorkers();
    await first.storage.close();
  }
});

test('an agent can schedule “Remind me every 5 mins” from signed-in web chat', async (t) => {
  const state = await mkdtemp(join(tmpdir(), 'cowork-schedule-chat-'));
  process.env.COWORK_STATE_DIR = state;
  process.env.OPENROUTER_API_KEY = 'test-key';
  const { respond } = await import('../cowork.ts');
  const { mastra } = await import('../index.ts');
  const { coworkStorage, agents } = await import('../agents/index.ts');
  const { agentRequestClassifier } = await import('../classifiers/agent-request.ts');
  const { inputGuardrails } = await import('../guardrails/input.ts');
  const { moderation } = await import('../processors/moderation.ts');
  const { systemPromptScrubber } = await import('../guardrails/system-prompt.ts');
  const { MockLanguageModelV4 } = await import('ai/test');
  const workspace = 'b'.repeat(48);
  const thread = 'c'.repeat(48);
  t.after(async () => {
    await mastra.stopWorkers();
    await coworkStorage.close();
    await rm(state, { recursive: true, force: true });
  });
  t.mock.method(agentRequestClassifier, 'decide', async () => ({
    answers: { role: { type: 'choice', choice: 'shared' } },
  }));
  t.mock.method(inputGuardrails, 'processInput', ({ messages }: { messages: unknown[] }) => messages);
  t.mock.method(moderation, 'processOutputStream', ({ part }: { part: unknown }) => part);
  t.mock.method(systemPromptScrubber, 'processOutputStream', ({ part }: { part: unknown }) => part);
  let savedId = '';
  t.mock.method(globalThis, 'fetch', async (url: string, options: RequestInit) => {
    assert.equal(url, 'http://127.0.0.1:4000/api/schedule/authorize');
    assert.equal(new Headers(options.headers).get('X-Cowork-Worker'), 'signed-turn');
    const { ID, ...data } = JSON.parse(String(options.body));
    savedId = ID;
    assert.deepEqual(data, { Kind: 'message', Text: 'Reminder.', ThreadID: thread });
    return Response.json({ token: 'signed-schedule' });
  });

  const model = new MockLanguageModelV4({ doGenerate: async ({ prompt, tools }) => {
    const context = JSON.stringify(prompt);
    assert.ok(tools?.some(tool => tool.name === 'scheduleAction'));
    assert.match(context, /Remind me every 5 mins/);
    const saved = context.includes('nextRun');
    return {
      content: saved ? [{ type: 'text', text: 'I’ll send a reminder here every five minutes.' }] : [{
        type: 'tool-call', toolCallId: 'schedule', toolName: 'scheduleAction',
        input: JSON.stringify({ action: { kind: 'message', text: 'Reminder.' }, when: { everyMinutes: 5 } }),
      }],
      finishReason: { unified: saved ? 'stop' : 'tool-calls', raw: undefined },
      usage: {
        inputTokens: { total: 1, noCache: 1, cacheRead: undefined, cacheWrite: undefined },
        outputTokens: { total: 1, text: 1, reasoning: undefined },
      },
      warnings: [],
    };
  } });
  agents['Sales Lead'].model = model;

  const result = await respond({
    Role: 'Sales Lead', TimeZone: 'America/Regina', WorkspaceID: workspace, ThreadID: thread,
    ScheduleSession: 'signed-turn',
    Messages: [{ Text: 'Remind me every 5 mins', Author: 'Casey', SenderID: 'member', At: new Date().toISOString() }],
  }, 'signed-in');
  assert.equal(result.Reply, 'I’ll send a reminder here every five minutes.');
  assert.equal(result.ApprovalRequests, undefined);
  assert.ok(savedId);
  assert.equal((await mastra.schedules.get(savedId))?.status, 'active');
});
