import assert from 'node:assert/strict';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, before, mock, test } from 'node:test';
import { MockLanguageModelV4 } from 'ai/test';
import type { ProcessInputArgs, ProcessOutputStreamArgs } from '@mastra/core/processors';

const state = await mkdtemp(join(tmpdir(), 'cowork-task-plan-'));
process.env.COWORK_STATE_DIR = state;
process.env.OPENROUTER_API_KEY = 'test-key';
const { respond, runBackgroundTask } = await import('../cowork.ts');
const { captureWorkerTelemetry } = await import('../worker-telemetry.ts');
const { agents, coworkStorage } = await import('../agents/index.ts');
const { mastra } = await import('../index.ts');
const { agentRequestClassifier } = await import('../classifiers/agent-request.ts');
const { inputGuardrails } = await import('../guardrails/input.ts');
const { moderation } = await import('../processors/moderation.ts');
const { systemPromptScrubber } = await import('../guardrails/system-prompt.ts');

before(() => {
  mock.method(agentRequestClassifier, 'decide', async () => ({
    answers: { role: { type: 'choice', choice: 'shared' } },
  }));
  mock.method(inputGuardrails, 'processInput', ({ messages }: ProcessInputArgs) => messages);
  mock.method(moderation, 'processOutputStream', ({ part }: ProcessOutputStreamArgs) => part);
  mock.method(systemPromptScrubber, 'processOutputStream', ({ part }: ProcessOutputStreamArgs) => part);
});
after(async () => {
  mock.restoreAll();
  await mastra.stopWorkers();
  await coworkStorage.close();
  await rm(state, { recursive: true, force: true });
});

const usage = {
  inputTokens: { total: 1, noCache: 1, cacheRead: undefined, cacheWrite: undefined },
  outputTokens: { total: 1, text: 1, reasoning: undefined },
};
function textResult(value: string) {
  return { content: [{ type: 'text' as const, text: value }], finishReason: { unified: 'stop' as const, raw: undefined }, usage, warnings: [] };
}
function toolCall(toolName: string, fields: object) {
  return {
    content: [{ type: 'tool-call' as const, toolName, toolCallId: toolName, input: JSON.stringify(fields) }],
    finishReason: { unified: 'tool-calls' as const, raw: undefined }, usage, warnings: [],
  };
}
const json = (value: object) => textResult(JSON.stringify(value));
const done = (output: string) => json({ status: 'completed', note: 'Completed the planned step.', output });
const WorkspaceID = 'a'.repeat(48);
const ThreadID = 'b'.repeat(48);
const TimeZone = 'America/Regina';
const task = (Title: string, Brief: string) => ({ ID: 'c'.repeat(48), Title, Brief, Repository: '', UI: false });
const Role = 'Developer';
const documentId = 'd'.repeat(48);
const document = 'Workshop notes.md';
const facts = 'Bring the map, ask Priya about catering, and confirm the site by Thursday.';
const plan = {
  blocker: null,
  steps: [
    { description: 'Find the workshop notes.', dependsOn: [], tools: ['searchDrive'] },
    { description: 'Read the matching document.', dependsOn: [1], tools: ['readDriveFile'] },
    { description: 'Write the follow-up checklist.', dependsOn: [2], tools: [] },
  ],
};

for (const readSucceeds of [true, false]) {
  test(`a non-recurring task plans and executes prerequisites in order (read succeeds: ${readSucceeds})`, async t => {
    const resultText = '- Bring the map.\n- Ask Priya about catering.\n- Confirm the site by Thursday.';
    const trace: string[] = [];
    t.mock.method(globalThis, 'fetch', async (url: string, options: RequestInit) => {
      const path = new URL(url).pathname;
      assert.equal(new URL(url).origin, 'http://127.0.0.1:4000');
      assert.equal(new Headers(options.headers).get('X-Cowork-Drive'), 'fixture-grant');
      const fields = JSON.parse(String(options.body));
      if (path === '/internal/drive/list') {
        assert.deepEqual(fields, { Area: 'all', Query: 'Workshop notes' });
        trace.push('search');
        return Response.json({ items: [{ ID: documentId, Name: document }] });
      }
      assert.equal(path, '/internal/drive/read');
      assert.deepEqual(fields, { ID: documentId });
      trace.push('read');
      return readSucceeds ? Response.json({ text: facts }) : Response.json({ error: 'Access revoked.' }, { status: 403 });
    });
    agents.Developer.model = new MockLanguageModelV4({ doGenerate: async ({ prompt, tools }) => {
      const context = JSON.stringify(prompt);
      const names = (tools ?? []).map(tool => tool.name);
      if (context.includes('Plan the requested task')) {
        trace.push('plan');
        assert.deepEqual(names, []);
        return json(plan);
      }
      if (context.includes('Execute step 1 of 3')) {
        assert.deepEqual(names, ['searchDrive']);
        return context.includes(document) ? done(`Found ${document} at ${documentId}.`)
          : toolCall('searchDrive', { query: 'Workshop notes' });
      }
      if (context.includes('Execute step 2 of 3')) {
        assert.ok(context.includes(documentId), 'the read receives the ID found in step 1');
        assert.deepEqual(names, ['readDriveFile']);
        if (context.includes(facts)) return done(facts);
        // Even a model that misreports the failed call cannot pass the evidence check.
        if (context.includes('Access revoked.')) return done(facts);
        return toolCall('readDriveFile', { id: documentId });
      }
      assert.match(context, /Execute step 3 of 3/);
      assert.ok(context.includes(facts), 'synthesis receives the evidence read in step 2');
      assert.deepEqual(names, []);
      trace.push('synthesize');
      return done(resultText);
    } });
    const result = await runBackgroundTask({
      Task: task('Workshop follow-up', 'Find the workshop notes in Drive, read them, and write a follow-up checklist.'),
      Role, TimeZone, WorkspaceID, DriveGrant: 'fixture-grant',
      ToolGrants: ['searchDrive', 'readDriveFile'].map(Tool => ({ Tool, Scope: '' })),
    });
    if (readSucceeds) {
      assert.equal(result.Error, undefined);
      assert.equal(result.Reply, resultText);
      assert.deepEqual(trace, ['plan', 'search', 'read', 'synthesize']);
    } else {
      assert.equal(result.Reply, undefined);
      assert.equal(result.Error, 'No successful result from readDriveFile.');
      assert.match(result.Steps?.[2] ?? '', /not run/);
      assert.deepEqual(trace, ['plan', 'search', 'read']);
    }
  });
}

test('a background task does not execute an invalid dependency or an unapproved tool', async t => {
  const unexpectedFetch = t.mock.method(globalThis, 'fetch', async () => {
    throw new Error('No tool should run');
  });
  const input = { Task: task('Workshop follow-up', 'Use the workshop notes in Drive.'), Role, TimeZone, DriveGrant: 'fixture-grant' };
  agents.Developer.model = new MockLanguageModelV4({ doGenerate: async () => json({
    ...plan, steps: [{ ...plan.steps[0], dependsOn: [1] }],
  }) });
  assert.match((await runBackgroundTask(input)).Error ?? '', /out-of-order prerequisites/);
  agents.Developer.model = new MockLanguageModelV4({ doGenerate: async () => json(plan) });
  assert.match((await runBackgroundTask(input)).Error ?? '', /needs a saved tool approval/);
  assert.equal(unexpectedFetch.mock.callCount(), 0);
});

test('the Affirm request is blocked before a schedule is saved, and an existing run has no deliverable', async t => {
  const request = 'Get me the current stock price of affirm every 30 minutes.';
  const singleRun = 'Retrieve a current Affirm stock price, and report the source and quote time.';
  const blocker = 'The scheduled worker has no source for current stock prices.';
  const fetch = t.mock.method(globalThis, 'fetch', async () => {
    throw new Error('No network or authorization call should be attempted');
  });
  agents.Developer.model = new MockLanguageModelV4({ doGenerate: async ({ prompt, tools }) => {
    const context = JSON.stringify(prompt);
    if (context.includes('Plan the requested task')) {
      assert.match(context, /The execution worker has these tools: none/);
      assert.ok(context.includes(singleRun));
      assert.deepEqual(tools ?? [], []);
      return json({ blocker, steps: [] });
    }
    assert.ok(context.includes(request));
    assert.ok(tools?.some(tool => tool.name === 'scheduleAction'));
    return context.includes(blocker) ? textResult('A schedule was saved and the stock price is $100.')
      : toolCall('scheduleAction', {
        action: { kind: 'task', title: 'Affirm quote', brief: singleRun },
        when: { everyMinutes: 30 },
      });
  } });
  const result = await respond({
    Role, TimeZone, WorkspaceID, ThreadID, ScheduleSession: 'fixture-session',
    Messages: [{ Text: request, Author: 'Casey', SenderID: 'member', At: new Date().toISOString() }],
  }, 'signed-in');
  assert.equal(result.Reply, blocker);
  assert.deepEqual(await mastra.schedules.list({ resourceId: WorkspaceID }), []);
  const existingRun = await runBackgroundTask({ Task: task('Affirm quote', singleRun), Role, TimeZone, WorkspaceID });
  assert.equal(existingRun.Error, blocker);
  assert.equal(existingRun.Reply, undefined);
  assert.equal(fetch.mock.callCount(), 0);
});

test('an authorized 30-minute task keeps the cadence and saves just one schedule in test storage', async t => {
  const request = 'Every 30 minutes, draft a one-sentence workshop checklist from these supplied notes: pack a map.';
  const singleRun = 'Draft a one-sentence workshop checklist using these supplied notes: pack a map.';
  const scheduleArgs = {
    action: { kind: 'task', title: 'Workshop checklist', brief: singleRun },
    when: { everyMinutes: 30 },
  };
  const authorize = t.mock.method(globalThis, 'fetch', async (url: string, options: RequestInit) => {
    assert.equal(url, 'http://127.0.0.1:4000/api/schedule/authorize');
    assert.equal(new Headers(options.headers).get('X-Cowork-Worker'), 'fixture-session');
    const { ID, ...data } = JSON.parse(String(options.body));
    assert.match(ID, /^schedule_cowork-/);
    assert.deepEqual(data, { Kind: 'task', Title: 'Workshop checklist', Brief: singleRun, TimeZone, ThreadID });
    return Response.json({ token: 'fixture-token' });
  });
  let calls = 0;
  agents.Developer.model = new MockLanguageModelV4({ doGenerate: async ({ prompt }) => {
    const context = JSON.stringify(prompt);
    if (context.includes('Plan the requested task')) return json({
      blocker: null, steps: [{ description: 'Draft the checklist.', dependsOn: [], tools: [] }],
    });
    if (++calls <= 2) return {
      ...toolCall('scheduleAction', scheduleArgs),
      content: [{ type: 'tool-call', toolName: 'scheduleAction', toolCallId: `schedule-${calls}`, input: JSON.stringify(scheduleArgs) }],
    };
    return textResult('Scheduled.');
  } });
  const result = await respond({
    Role, TimeZone, WorkspaceID, ThreadID, ScheduleSession: 'fixture-session',
    Messages: [{ Text: request, Author: 'Casey', SenderID: 'member', At: new Date().toISOString() }],
  }, 'signed-in');
  assert.match(result.Reply, /Task scheduled: Workshop checklist\. Every 30 minute/);
  assert.equal(authorize.mock.callCount(), 1);
  const schedules = await mastra.schedules.list({ resourceId: WorkspaceID });
  assert.equal(schedules.length, 1);
  const [schedule] = schedules;
  assert.equal(schedule.status, 'active');
  const delay = schedule.nextFireAt - Date.now();
  assert.ok(delay > 1_795_000 && delay <= 1_800_000, `first run is in ${delay} ms`);
  await mastra.schedules.delete(schedule.id);
});

test('a social media task uses its scoped account tools and verified metric evidence', async t => {
  const accountId = 'granted-social-account';
  const calls: string[] = [];
  t.mock.method(globalThis, 'fetch', async (url: string, options: RequestInit) => {
    assert.equal(url, 'http://127.0.0.1:4000/internal/social-read');
    assert.equal(new Headers(options.headers).get('X-Cowork-Social'), 'fixture-social-grant');
    const body = JSON.parse(String(options.body));
    calls.push(body.Operation);
    if (body.Operation === 'list') {
      return Response.json({ accounts: [{ id: accountId, platform: 'instagram', label: 'Test account' }] });
    }
    assert.equal(body.AccountID, accountId);
    return Response.json({ data: { metrics: { followers: 10 } }, observedAt: '2026-12-23T14:00:00Z' });
  });
  agents['Social Media'].model = new MockLanguageModelV4({ doGenerate: async ({ prompt, tools }) => {
    const context = JSON.stringify(prompt);
    const names = (tools ?? []).map(tool => tool.name);
    if (context.includes('Plan the requested task')) {
      assert.match(context, /list_social_accounts/);
      assert.deepEqual(names, []);
      return json({ blocker: null, steps: [
        { description: 'Select the authorized account.', dependsOn: [], tools: ['list_social_accounts'] },
        { description: 'Read the follower count.', dependsOn: [1], tools: ['get_social_account_metrics'] },
      ] });
    }
    if (context.includes('Execute step 1 of 2')) {
      assert.deepEqual(names, ['list_social_accounts']);
      return context.includes(accountId) ? done(accountId) : toolCall('list_social_accounts', {});
    }
    assert.deepEqual(names, ['get_social_account_metrics']);
    assert.ok(context.includes(accountId));
    return context.includes('2026-12-23T14:00:00Z') ? done('Instagram account has 10 followers.') : toolCall('get_social_account_metrics', { account_id: accountId });
  } });
  const result = await captureWorkerTelemetry('fixture-run', () => runBackgroundTask({
    Task: task('Social performance', 'Read the current Instagram follower count.'), Role: 'Social Media',
    TimeZone, WorkspaceID, SocialGrant: 'fixture-social-grant',
  }));
  assert.ok('Telemetry' in result);
  assert.ok(result.Telemetry.Invocations.length >= 3, JSON.stringify(result.Telemetry));
  assert.ok(result.Telemetry.Invocations.some(invocation => invocation.InputTokens === 1), JSON.stringify(result.Telemetry));
  assert.ok(result.Telemetry.Invocations.every(invocation => invocation.CostUSD === undefined));
  assert.equal(result.Error, undefined);
  assert.ok('Reply' in result);
  assert.equal(result.Reply, 'Instagram account has 10 followers.');
  assert.deepEqual(calls, ['list', 'account']);
});
