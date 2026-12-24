import assert from 'node:assert/strict';
import { createHmac } from 'node:crypto';
import { once } from 'node:events';
import { mkdtemp, rm } from 'node:fs/promises';
import { createServer } from 'node:http';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import type { CreatedAgentSignal } from '@mastra/core/agent';
import type { RequestContext } from '@mastra/core/request-context';

test('Slack provisions named apps and routes managed and legacy installs to registered agents', { timeout: 15_000 }, async (t) => {
  const state = await mkdtemp(join(tmpdir(), 'cowork-slack-'));
  t.after(() => rm(state, { recursive: true, force: true }));
  const team = 'TWORKSPACE';
  const workspace = 'a'.repeat(48);
  const installs = {
    shared: { app: 'ASHARED', bot: 'UBOTSHARED', token: 'shared-token', secret: 'shared-secret' },
    ada: { app: 'AADA', bot: 'UBOTADA', token: 'ada-token', secret: 'ada-secret' },
  };
  const workspaceAgents = [
    { ID: 'product-manager', Name: 'Nova', Role: 'Product Manager' },
    { ID: 'social-media', Name: 'Atlas', Role: 'Social Media' },
  ];
  const created = new Map<string, {
    app: string; bot: string; token: string; secret: string; name: string; webhook: string; callback: string;
  }>();
  let rotations = 0;
  let exchanges = 0;
  let reminderWrites = 0;
  let digestWrites = 0;
  let sharedState = '';
  let privateState = '';
  let privateMessages = 0;
  let reconcileMetadata: string | undefined;
  let sharedMessages = 0;
  let sharedInstallation = '';
  const localDigestDue = '2099-07-01T07:00';
  const digestDue = '2099-07-01T11:00:00Z';
  const due = new Date(Date.now() + 3_600_000).toISOString();
  const taskList = "Here's what's on the board:\n\n1. **Build Next.js kids book fair landing page** — Failed\n2. **Get Mails** — Assigned";
  const fencedTaskList = '```vbnet\n' + taskList + '\n```';
  const longReply = '**Long reply**\n\n' + 'Line. '.repeat(2_000);
  const posted: (string | undefined)[] = [];
  const sdkPosts = new Map<string | undefined, Record<string, string>>();
  const customPosts = new Map<string | null, URLSearchParams>();
  const feedback: { token: string | null; method: string; body: URLSearchParams }[] = [];
  const presenceUpdates: string[] = [];
  const approvalCards: { channel: string; user: string; blocks: unknown }[] = [];
  const approvalClaims: { actor: string; decision: string; conversation: string; promptId: string }[] = [];
  const cardId = 'd'.repeat(32);
  const releaseSlowStatus = Promise.withResolvers<void>();
  const toolStatus = Promise.withResolvers<void>();
  t.after(() => { releaseSlowStatus.resolve(); toolStatus.resolve(); });
  const sdk = createServer(async (req, res) => {
    const path = req.url?.split('?')[0];
    const user = { id: 'UMEMBER', team_id: team, real_name: 'Workspace Member' };
    const replies: Record<string, object> = {
      '/users.info': { user },
      '/conversations.history': { messages: [] },
      '/conversations.replies': { messages: [
        { type: 'message', ts: '1700000000.000001', user: 'UMEMBER', text: 'I proposed the teal banner.' },
        { type: 'message', ts: '1700000000.000004', user: 'UTHIRD', text: 'I sent a later message.' },
      ] },
      '/conversations.info': { channel: { name: 'general' } },
      '/chat.postMessage': { ts: '1700000001.000001' },
      '/chat.postEphemeral': { message_ts: '1700000001.000002' },
      '/assistant.threads.setStatus': {},
    };
    if (path === '/chat.postMessage' || path === '/chat.postEphemeral') {
      const chunks: Buffer[] = [];
      for await (const chunk of req) chunks.push(chunk);
      const body = Buffer.concat(chunks).toString();
      const fields = req.headers['content-type']?.includes('application/json') ? JSON.parse(body) : Object.fromEntries(new URLSearchParams(body));
      if (path === '/chat.postMessage') {
        sdkPosts.set(req.headers.authorization, fields);
        posted.push(req.headers.authorization);
      } else if (fields.blocks) {
        approvalCards.push({ channel: fields.channel, user: fields.user, blocks: fields.blocks });
      }
    }
    res.setHeader('Content-Type', 'application/json');
    res.end(JSON.stringify(path && replies[path] ? { ok: true, ...replies[path] } : { ok: false, error: 'unknown_method' }));
  });
  sdk.listen(0, '127.0.0.1');
  await once(sdk, 'listening');
  t.after(() => { sdk.closeAllConnections(); sdk.close(); });
  const address = sdk.address();
  assert.ok(address && typeof address === 'object');

  Object.assign(process.env, {
    COWORK_STATE_DIR: state, COWORK_PUBLIC_URL: 'https://cowork.example',
    OPENROUTER_API_KEY: 'test-key',
    MASTRA_ENCRYPTION_KEY: 'test-encryption-key-for-slack-installations',
    AGENT_CONNECTIONS_MCP_URL: 'https://connections.example/mcp',
    SLACK_API_URL: `http://127.0.0.1:${address.port}/`,
    SLACK_CLIENT_ID: 'shared', SLACK_CLIENT_SECRET: 'secret', SLACK_SIGNING_SECRET: installs.shared.secret, SLACK_APP_ID: installs.shared.app,
    SLACK_ADA_CLIENT_ID: 'ada', SLACK_ADA_CLIENT_SECRET: 'secret', SLACK_ADA_SIGNING_SECRET: installs.ada.secret, SLACK_ADA_APP_ID: installs.ada.app,
  });

  const bridgeCalls: string[] = [];
  let mailCalls = 0;
  t.mock.method(globalThis, 'fetch', async (input: string | URL, init?: RequestInit) => {
    const url = new URL(input);
    switch (url.pathname) {
      case '/api/slack-context':
        if (new Headers(init?.headers).get('cookie')?.includes('expired-session=1')) {
          return Response.json({ error: 'Sign in to continue.' }, { status: 401 });
        }
        return Response.json({ id: workspace, role: 'Developer', owner: true, agents: workspaceAgents });
      case '/api/tooling.tokens.rotate':
        rotations++;
        assert.equal((init?.body as URLSearchParams).get('refresh_token'), 'xoxe-1-test');
        return Response.json({ ok: true, team_id: team, token: 'configuration-access', refresh_token: 'xoxe-1-rotated',
          exp: Math.floor(Date.now() / 1000) + 3600 });
      case '/api/apps.manifest.create': {
        assert.equal((init?.headers as Record<string, string>).Authorization, 'Bearer configuration-access');
        const manifest = JSON.parse((init?.body as URLSearchParams).get('manifest')!);
        const name = manifest.display_information.name as string;
        assert.equal(manifest.features.bot_user.display_name, name);
        assert.equal(manifest.features.bot_user.always_online, true);
        const client = 'client-' + name;
        const config = {
          name, app: 'A' + name.toUpperCase(), bot: 'UBOT' + name.toUpperCase(), token: 'token-' + name, secret: 'secret-' + name,
          webhook: new URL(manifest.settings.event_subscriptions.request_url).pathname,
          callback: new URL(manifest.oauth_config.redirect_urls[0]).pathname,
        };
        created.set(client, config);
        return Response.json({ ok: true, app_id: config.app, credentials: {
          client_id: client, client_secret: 'client-secret-' + name, signing_secret: config.secret,
        } });
      }
      case '/api/apps.manifest.export':
        assert.equal(new Headers(init?.headers).get('authorization'), 'Bearer configuration-access');
        return Response.json({ ok: true, manifest: { features: { bot_user: { display_name: 'Existing bot', always_online: false } },
          settings: { event_subscriptions: { bot_events: ['app_mention'] } }, oauth_config: { scopes: { bot: ['users:read'] } } } });
      case '/api/apps.manifest.update': {
        const args = init?.body as URLSearchParams;
        const manifest = JSON.parse(args.get('manifest')!);
        if (manifest.features.bot_user.always_online === false) {
          assert.deepEqual(manifest.oauth_config.scopes.bot, ['users:read', 'users:read.email']);
          return Response.json({ ok: true });
        }
        assert.deepEqual(manifest.features.bot_user, { display_name: 'Existing bot', always_online: true });
        assert.deepEqual(manifest.settings.event_subscriptions.bot_events, ['app_mention']);
        presenceUpdates.push(args.get('app_id')!);
        return Response.json({ ok: true });
      }
      case '/api/oauth.v2.access': {
        exchanges++;
        const input = init?.body as URLSearchParams;
        const client = input.get('client_id')!;
        const { app, bot, token } = created.get(client) ?? installs[client as keyof typeof installs];
        return Response.json({ ok: true, app_id: app, bot_user_id: bot, access_token: token, token_type: 'bot',
          team: { id: input.get('code') === 'wrong-team' ? 'TOTHER' : team } });
      }
      case '/api/users.info':
        feedback.push({ token: new Headers(init?.headers).get('authorization'), method: 'identity', body: url.searchParams });
        return Response.json({ ok: true, user: { id: url.searchParams.get('user'), team_id: team, tz: 'America/Regina',
          is_email_confirmed: true, profile: { email: 'owner@example.test' } } });
      case '/api/assistant.threads.setStatus': {
        const token = new Headers(init?.headers).get('authorization');
        const body = init?.body as URLSearchParams;
        feedback.push({ token, method: 'status', body });
        if (token === 'Bearer ada-token' && body.get('thread_ts') === '1700000000.000001') {
          if (body.get('status') === 'is thinking…') await releaseSlowStatus.promise;
          if (body.get('status') === 'is looking up Cowork tasks…') toolStatus.resolve();
        }
        return Response.json(token === 'Bearer shared-token' ? { ok: false, error: 'missing_scope' } : { ok: true });
      }
      case '/api/chat.postEphemeral':
        feedback.push({ token: new Headers(init?.headers).get('authorization'), method: 'ack', body: init?.body as URLSearchParams });
        return Response.json({ ok: true });
      case '/api/chat.postMessage': {
        const token = new Headers(init?.headers).get('authorization');
        customPosts.set(token, init?.body as URLSearchParams);
        if (token === 'Bearer token-Atlas' && (init?.body as URLSearchParams).has('username')) return Response.json({ ok: false, error: 'missing_scope' });
        posted.push(token ?? undefined);
        return Response.json({ ok: true, ts: '1700000001.000001' });
      }
      case '/api/conversations.info': {
        const channel = url.searchParams.get('channel') || (init?.body as URLSearchParams)?.get?.('channel') || '';
        if (channel === 'DPRIVATECOWORK') return Response.json({ ok: true, channel: { is_im: true, user: 'UMEMBER' } });
        return Response.json({ ok: true, channel: { name: 'workspace', is_channel: true, is_private: ['CPRIVATE', 'GSHARED'].includes(channel) } });
      }
      case '/api/conversations.replies':
        if (reconcileMetadata) return Response.json({ ok: true, messages: [{ ts: '1700000001.000001', user: 'UBOTATLAS', metadata: JSON.parse(reconcileMetadata) }] });
        return Response.json({ ok: true, messages: [] });
      case '/internal/channel-tools/slack-lifecycle':
        return Response.json({ ok: true });
      case '/api/conversations.members':
        return Response.json({ ok: true, members: ['UMEMBER', 'UBOTATLAS'], response_metadata: { next_cursor: '' } });
      case '/internal/channel-tools/available': {
        const actor = JSON.parse(String(init?.body));
        return Response.json({ agentID: actor.AgentInstance ?? 'developer' });
      }
      case '/internal/channel-tools/approval/request': {
        const payload = JSON.parse(String(init?.body));
        assert.equal(payload.SenderID, 'UMEMBER');
        assert.equal(payload.Data.Tool, 'findTasks');
        assert.equal(payload.Data.RunID, 'cowork:' + workspace + ':approval-fixture');
        return Response.json({ ID: cardId });
      }
      case '/internal/channel-tools/approval/claim': {
        const payload = JSON.parse(String(init?.body));
        assert.equal(payload.Data.ID, cardId);
        approvalClaims.push({ actor: payload.SenderID, decision: payload.Data.Decision, conversation: payload.Conversation, promptId: payload.Data.PromptID });
        return Response.json({ error: 'This approval has already been decided.' }, { status: 409 });
      }
      case '/internal/channel-tools/approval/prompt': {
        const payload = JSON.parse(String(init?.body));
        assert.equal(payload.Conversation, 'slack:CGENERAL:1700000000.000009');
        assert.deepEqual(payload.Data, { ID: cardId, PromptID: '1700000001.000002' });
        return Response.json({ ok: true });
      }
      case '/internal/channel-tools/context': {
        const actor = JSON.parse(String(init?.body));
        bridgeCalls.push(actor.Agent);
        assert.equal(actor.WorkspaceID, workspace);
        if (actor.Agent.startsWith('agent:')) {
          const agent = workspaceAgents.find(({ ID }) => ID === actor.AgentInstance);
          assert.ok(agent);
          assert.equal(actor.Agent, 'agent:' + agent.ID);
          const isDM = actor.Conversation.startsWith('slack:D');
          assert.equal(actor.VerifiedSlackEmail, isDM ? 'owner@example.test' : undefined);
          return Response.json({
            Role: agent.Role, AgentName: agent.Name + ' Updated',
            AgentConnectionWorkspace: workspace, AgentConnectionKey: 'workspace-key',
            AgentConnectionIDs: agent.ID === 'product-manager' ? ['granted-mail'] : [],
            CanScheduleGmailDigest: isDM,
            ...(isDM && { DriveGrant: 'private-drive-grant', PrivateMemory: { Revision: 'r1', Items: ['Prefers short replies.'] } }),
            GmailDigestBlocker: isDM ? undefined : 'Ask in a direct message to set up Gmail digests.',
          });
        }
        return Response.json({ Role: 'Developer', AgentName: actor.Agent ? 'Ada' : 'Cowork' });
      }
      case '/internal/channel-tools/slack-message':
        return Response.json({ Sync: true });
      case '/internal/channel-tools/shared-slack/status':
        { const conversation = JSON.parse(String(init?.body)).Conversation; return Response.json({ State: conversation.includes('GSHARED') ? sharedState : conversation.includes('DPRIVATECOWORK') ? privateState : '' }); }
      case '/internal/channel-tools/shared-slack/link': {
        const payload = JSON.parse(String(init?.body));
        assert.equal(payload.VerifiedSlackEmail, 'owner@example.test');
        assert.deepEqual(payload.Data.Audience, ['owner@example.test']);
        assert.equal(payload.Data.LinkCode, 'a'.repeat(48));
        assert.equal(payload.Data.Text, '');
        if (payload.Conversation.includes('DPRIVATECOWORK')) {
          assert.equal(payload.Data.ParticipantID, 'UMEMBER');
          privateState = 'pending';
          return Response.json({ State: privateState, ThreadID: 'c'.repeat(48) });
        }
        sharedState = 'pending';
        return Response.json({ State: sharedState, ThreadID: 'b'.repeat(48) });
      }
      case '/internal/channel-tools/shared-slack/message': {
        const payload = JSON.parse(String(init?.body));
        assert.equal(payload.VerifiedSlackEmail, 'owner@example.test');
        assert.deepEqual(payload.Data.Audience, ['owner@example.test']);
        if (payload.Conversation.includes('DPRIVATECOWORK')) {
          assert.equal(payload.Data.ParticipantID, 'UMEMBER');
          privateMessages++;
          return Response.json({ ThreadID: 'c'.repeat(48) });
        }
        sharedMessages++;
        sharedInstallation = payload.Installation;
        return Response.json({ ThreadID: 'b'.repeat(48) });
      }
      case '/internal/channel-tools/shared-slack/delivery': {
        const payload = JSON.parse(String(init?.body));
        assert.deepEqual(payload.Data.Audience, ['owner@example.test']);
        return Response.json({ authorized: payload.Data.ID === 'approved-message' });
      }
      case '/internal/channel-tools/memory': {
        const actor = JSON.parse(String(init?.body));
        assert.equal(actor.VerifiedSlackEmail, 'owner@example.test');
        assert.deepEqual(actor.Data, { Revision: 'r1', Items: ['Prefers short replies.', 'Works in Eastern time.'] });
        return Response.json({ saved: true });
      }
      case '/internal/channel-tools/task':
        return Response.json({ workspace: { Tasks: [{
          ID: 'new-task', Title: 'Build Next.js landing page', Status: 'Blocked', Error: 'A Next.js runner is required.',
        }] } }, { headers: { 'X-Cowork-Record-Id': 'new-task' } });
      case '/internal/channel-tools/task/find': {
        const actor = JSON.parse(String(init?.body));
        assert.equal(actor.WorkspaceID, workspace);
        assert.deepEqual(actor.Data, { Query: 'Review' });
        return Response.json({ tasks: [{ ID: 'existing', Title: 'Review', Status: 'Assigned', Author: 'Workspace Member' }], more: false });
      }
      case '/internal/channel-tools/task/update': {
        const actor = JSON.parse(String(init?.body));
        assert.equal(actor.WorkspaceID, workspace);
        assert.deepEqual(actor.Data, { ID: 'existing', ExpectedStatus: 'Assigned', Status: 'Completed' });
        return Response.json({ workspace: { Tasks: [{ ID: 'existing', Title: 'Review', Status: 'Completed' }] } }, {
          headers: { 'X-Cowork-Record-Id': 'existing' },
        });
      }
      case '/internal/channel-tools/task/schedule/update': {
        const actor = JSON.parse(String(init?.body));
        assert.deepEqual(actor.Data, { ID: 'schedule', Action: 'pause' });
        return Response.json({ ID: 'schedule', Title: 'Draft', Status: 'Paused' }, {
          headers: { 'X-Cowork-Record-Id': 'schedule' },
        });
      }
      case '/internal/channel-tools/task/schedule': {
        const actor = JSON.parse(String(init?.body));
        assert.equal(actor.WorkspaceID, workspace);
        if (actor.Data.GmailConnectionID) {
          assert.equal(actor.VerifiedSlackEmail, 'owner@example.test');
          assert.deepEqual(actor.Data, {
            GmailConnectionID: 'granted-mail', LocalDue: localDigestDue, Recurrence: 'daily', TimeZone: 'America/New_York',
            Title: 'Unread Gmail digest', Brief: 'Summarize unread inbox messages, highlight actions, and flag any deadlines.',
          });
          digestWrites++;
          return Response.json({ ID: 'digest', Title: 'Unread Gmail digest', Status: 'Scheduled',
            ScheduledFor: digestDue, ScheduledTimeZone: 'America/New_York', Recurrence: 'daily' }, {
            headers: { 'X-Cowork-Record-Id': 'digest' },
          });
        }
        assert.deepEqual(actor.Data, { Title: 'Draft', Brief: 'Draft the brief', DelaySeconds: 3600, TimeZone: 'America/Regina' });
        return Response.json({ workspace: { Tasks: [{ ID: 'schedule', Title: 'Draft', Status: 'Scheduled', ScheduledFor: due }] } }, {
          headers: { 'X-Cowork-Record-Id': 'schedule' },
        });
      }
      case '/internal/channel-tools/reminder': {
        const actor = JSON.parse(String(init?.body));
        assert.equal(actor.WorkspaceID, workspace);
        assert.equal(actor.AgentInstance, 'product-manager');
        assert.deepEqual(actor.Data, { Text: 'Review the brief', Due: due });
        reminderWrites++;
        return Response.json({ ID: 'saved-reminder', Text: actor.Data.Text, Due: actor.Data.Due }, {
          headers: { 'X-Cowork-Record-Id': 'saved-reminder' },
        });
      }
      case '/mcp': {
        assert.equal(new Headers(init?.headers).get('authorization'), 'Bearer workspace-key');
        const { id, method, params } = JSON.parse(String(init?.body));
        if (id === undefined) return new Response(null, { status: 202 });
        let result;
        if (method === 'initialize') {
          result = { protocolVersion: params.protocolVersion, capabilities: { tools: {} }, serverInfo: { name: 'test', version: '1' } };
        } else if (method === 'tools/list') {
          result = { tools: ['gmail_search', 'gmail_read'].map((name) => ({
            name, inputSchema: { type: 'object', properties: { connection_id: { type: 'string' } } },
            annotations: { readOnlyHint: true },
          })) };
        } else if (method === 'tools/call' && params.name === 'list_connections') {
          result = { content: [], structuredContent: { connections: [{ id: 'granted-mail', kind: 'gmail' }, { id: 'other-mail', kind: 'gmail' }] } };
        } else if (method === 'tools/call' && params.name === 'gmail_search') {
          assert.equal(params.arguments.connection_id, 'granted-mail');
          mailCalls++;
          result = { content: [], structuredContent: { matches: 1 } };
        } else {
          throw new Error('Unexpected MCP request');
        }
        return Response.json({ jsonrpc: '2.0', id, result });
      }
      default:
        throw new Error('Unexpected request to ' + url.pathname);
    }
  });

  const { mastra } = await import('../index.ts');
  const { agentRequestClassifier } = await import('../classifiers/agent-request.ts');
  const { developer } = await import('../agents/index.ts');
  t.mock.method(agentRequestClassifier, 'decide', async ({ state }: { state: unknown }) => ({
    answers: { role: { type: 'choice', choice: JSON.stringify(state).includes('Draft a sales email') ? 'Sales Lead' : 'shared' } },
  }));
  const { createSlackHandler, deliverSharedSlackMessage } = await import('./slack.ts');
  const handler = createSlackHandler(mastra, true);
  const canonical = '/api/agents/developer/channels/slack/webhook';
  assert.equal(mastra.getAgent('Developer'), developer);
  assert.equal(developer.getChannels()?.getWebhookRoutes()[0]?.path, canonical);
  const workspaceTools = await developer.listTools();
  for (const name of ['createTask', 'createReminder', 'findTasks', 'updateTask', 'scheduleTask']) {
    assert.ok(Object.hasOwn(workspaceTools, name));
  }

  const turns: Promise<unknown>[] = [];
  const modelCalls: string[] = [];
  t.mock.method(developer, 'stream', async (message: CreatedAgentSignal, { requestContext }: { requestContext: RequestContext }) => {
    const tools = await developer.listTools({ requestContext });
    assert.deepEqual(Object.keys(tools), [
      ...Object.keys(workspaceTools), 'scheduleAction', 'listScheduledActions', 'manageScheduledAction',
    ]);
    assert.equal(message.attributes?.user_id, 'UMEMBER');
    const prompt = String(message.contents);
    modelCalls.push(prompt);
    if (prompt.includes('Approval fixture')) return {
      runId: 'cowork:' + workspace + ':approval-fixture',
      text: Promise.resolve(''),
      fullStream: [{ type: 'tool-call-approval', payload: { toolName: 'findTasks', toolCallId: 'find-call', args: { query: 'review' } } }],
    };
    if (prompt.includes('timing fixture')) {
      releaseSlowStatus.resolve();
      return {
        text: toolStatus.promise.then(() => 'Cowork reply'),
        fullStream: [{ type: 'tool-call', payload: { toolName: 'findTasks' } }],
      };
    }
    return { text: Promise.resolve(prompt.includes('long formatted reply') ? longReply : 'Cowork reply'), fullStream: [] };
  });

  const request = (path: string, options?: RequestInit) => new Request('https://cowork.example' + path, options);
  const send = async (path: string, payload: object, secret: string, time = Math.floor(Date.now() / 1000)) => {
    const body = JSON.stringify(payload);
    const signature = createHmac('sha256', secret).update(`v0:${time}:${body}`).digest('hex');
    return handler(request(path, {
      method: 'POST', body,
      headers: { 'Content-Type': 'application/json', 'x-slack-request-timestamp': String(time), 'x-slack-signature': 'v0=' + signature },
    }));
  };

  const challenge = { type: 'url_verification', challenge: 'slack-challenge' };
  assert.equal((await send(canonical, challenge, installs.shared.secret)).status, 401);
  assert.equal((await send(canonical, challenge, installs.ada.secret, 1)).status, 401);
  const verified = await send(canonical, challenge, installs.ada.secret);
  assert.equal(verified.status, 200);
  assert.equal(await verified.text(), challenge.challenge);

  for (const slug of ['', '/ada']) {
    const started = await handler(request('/api/slack' + slug, {
      method: 'POST', body: '{"action":"connect"}', headers: { 'Content-Type': 'application/json' },
    }));
    assert.equal(started.status, 200);
    const cookie = started.headers.get('Set-Cookie')?.split(';')[0];
    assert.ok(cookie);
    const { authorizationUrl } = await started.json();
    const nonce = new URL(authorizationUrl).searchParams.get('state');
    const callback = await handler(request(`/integrations/slack${slug}/oauth/callback?code=test&state=${nonce}`, {
      headers: { Cookie: cookie },
    }));
    assert.match(callback.headers.get('Location') ?? '', /slack=connected/);
  }

  // Capture background work so assertions run after both installations have replied.
  const channels = developer.getChannels()!;
  const handleWebhookEvent = channels.handleWebhookEvent.bind(channels);
  t.mock.method(channels, 'handleWebhookEvent', (platform: string, req: Request, options?: { waitUntil?: (task: Promise<unknown>) => void }) =>
    handleWebhookEvent(platform, req, { waitUntil: (task) => {
      turns.push(task);
      options?.waitUntil?.(task);
    } }));

  const event = ({ app, bot }: typeof installs.ada, channel = 'CGENERAL') => ({
    type: 'event_callback', api_app_id: app, team_id: team, event_id: 'E' + app,
    authorizations: [{ team_id: team, user_id: bot, is_bot: true }],
    event: { type: 'app_mention', user: 'UMEMBER', text: `<@${bot}> Hello from Slack`, channel, ts: '1700000000.000001' },
  });
  const longReplyEvent = event(installs.shared);
  longReplyEvent.event.text += '. Please send a long formatted reply.';
  const timingEvent = event(installs.ada);
  timingEvent.event.text += '. timing fixture';
  const results = await Promise.all([
    send('/integrations/slack/events', longReplyEvent, installs.shared.secret),
    send(canonical, timingEvent, installs.ada.secret),
  ]);
  assert.deepEqual(results.map(({ status }) => status), [200, 200]);
  await Promise.all(turns);
  assert.deepEqual(bridgeCalls.sort(), ['', 'ada']);
  assert.equal(modelCalls.length, 2);
  assert.ok(modelCalls.every((prompt) => prompt.includes('Hello from Slack')));
  assert.deepEqual(posted.sort(), ['Bearer ada-token', 'Bearer shared-token']);
  assert.match(sdkPosts.get('Bearer shared-token')?.text ?? '', /^\*Long reply\*\n\nLine\./);
  assert.equal(sdkPosts.get('Bearer shared-token')?.markdown_text, undefined);
  assert.equal(sdkPosts.get('Bearer ada-token')?.markdown_text, 'Cowork reply');
  const adaFeedback = feedback.filter(({ token }) => token === 'Bearer ada-token');
  assert.equal(adaFeedback[0]?.method, 'status');
  assert.deepEqual(adaFeedback.filter(({ method }) => method === 'status').map(({ body }) => body.get('status')),
    ['is thinking…', 'is looking up Cowork tasks…', '']);
  const fallback = feedback.filter(({ token, method }) => token === 'Bearer shared-token' && method === 'ack');
  assert.equal(fallback.length, 1);
  assert.equal(fallback[0]?.body.get('user'), 'UMEMBER');
  assert.equal(fallback[0]?.body.get('thread_ts'), '1700000000.000001');

  const outOfScope = event(installs.ada);
  outOfScope.event_id += '-sales';
  outOfScope.event.ts = '1700000000.000002';
  outOfScope.event.text = `<@${installs.ada.bot}> Draft a sales email`;
  assert.equal((await send(canonical, outOfScope, installs.ada.secret)).status, 200);
  await Promise.all(turns);
  assert.equal(modelCalls.length, 2);
  assert.equal(posted.length, 3);

  const dm = { ...event(installs.ada), event_id: 'EUNTHREADED_DM', event: {
    type: 'message', channel_type: 'im', user: 'UMEMBER', text: 'Hello in a DM', channel: 'DPRIVATE', ts: '1700000000.000003',
  } };
  assert.equal((await send(canonical, dm, installs.ada.secret)).status, 200);
  await Promise.all(turns);
  const dmFeedback = feedback.find(({ method, body }) => method === 'ack' && body.get('channel') === 'DPRIVATE');
  assert.equal(dmFeedback?.body.get('user'), 'UMEMBER');
  assert.equal(dmFeedback?.body.has('thread_ts'), false);
  assert.equal(sdkPosts.get('Bearer ada-token')?.thread_ts, undefined);

  for (const [index, agent] of workspaceAgents.entries()) {
    const endpoint = '/api/slack/agents/' + agent.ID;
    const initial = await (await handler(request(endpoint))).json();
    assert.equal(initial.needsToken, index === 0, JSON.stringify(initial));
    assert.equal(initial.setupOrigin, 'https://cowork.example');
    const wrongOrigin = await handler(request(endpoint, {
      method: 'POST', body: JSON.stringify({ action: 'connect' }),
      headers: { 'Content-Type': 'application/json', Origin: 'https://other.example' },
    }));
    assert.equal(wrongOrigin.status, 409);
    assert.match((await wrongOrigin.json()).error, /Open Cowork at cowork.example/);
    const start = async (refreshToken?: string) => {
      const started = await handler(request(endpoint, {
        method: 'POST', body: JSON.stringify({ action: 'connect', refreshToken }), headers: { 'Content-Type': 'application/json' },
      }));
      const result = await started.json();
      assert.equal(started.status, 200, JSON.stringify(result));
      const cookie = started.headers.get('Set-Cookie')?.split(';')[0];
      assert.ok(cookie);
      const authorization = new URL(result.authorizationUrl);
      assert.equal(authorization.searchParams.get('team'), team);
      assert.ok(authorization.searchParams.get('scope')?.split(',').includes('users:read.email'));
      const app = created.get(authorization.searchParams.get('client_id')!)!;
      assert.equal(app.name, agent.Name);
      const state = authorization.searchParams.get('state');
      return { app, callback: (code: string, expired = false) => handler(request(app.callback + '?code=' + code + '&state=' + state, {
        headers: { Cookie: cookie + (expired ? '; expired-session=1' : '') },
      })) };
    };
    let pending = await start(index === 0 ? 'xoxe-1-test' : undefined);
    if (!index) {
      const conflict = await pending.callback('wrong-team');
      assert.match(conflict.headers.get('Location') ?? '', /slack=conflict/);
      pending = await start();
      assert.equal(created.size, 1);
    }
    assert.equal((await send(pending.app.webhook, challenge, installs.ada.secret)).status, 401);
    assert.equal(await (await send(pending.app.webhook, challenge, pending.app.secret)).text(), challenge.challenge);
    const beforeCallback = exchanges;
    const callback = await pending.callback('test', index === 1);
    assert.match(callback.headers.get('Location') ?? '', index ? /slack=complete/ : /slack=connected/);
    if (index === 1) {
      assert.equal(exchanges, beforeCallback);
      const completion = callback.headers.getSetCookie().find(value => value.startsWith('cowork_slack_completion='));
      assert.ok(completion);
      assert.match(completion, new RegExp(`Path=${endpoint};`));
      assert.match(completion, /HttpOnly/);
      assert.match(completion, /Secure/);
      assert.ok(!callback.headers.get('Location')?.includes('code='));
      const complete = () => handler(request(endpoint, {
        method: 'POST', body: JSON.stringify({ action: 'complete' }),
        headers: { 'Content-Type': 'application/json', Origin: 'https://cowork.example', Cookie: completion.split(';')[0] },
      }));
      assert.deepEqual(await (await complete()).json(), { outcome: 'connected' });
      assert.deepEqual(await (await complete()).json(), { outcome: 'connected' });
      const missing = await handler(request('/integrations/slack/managed/' + 'f'.repeat(48) + '/oauth/callback'));
      assert.match(missing.headers.get('Location') ?? '', /slack=unmatched/);
    }
    assert.equal(exchanges, beforeCallback + 1);
    const status = await (await handler(request(endpoint))).json();
    assert.equal(status.name, agent.Name);
    assert.equal(status.appId, pending.app.app);
    assert.equal(status.needsVerification, false);
    const registered = mastra.getAgent(agent.Role);
    if (index === 0) {
      t.mock.method(registered, 'generate', async (brief: string, options: { system: string; activeTools: string[] }) => {
        assert.equal(brief, 'Draft\n\nDraft the brief');
        assert.match(options.system, /The execution worker has these tools: none/);
        assert.deepEqual(options.activeTools, []);
        return {
          finishReason: 'stop',
          object: { blocker: null, steps: [{ description: 'Draft the brief.', dependsOn: [], tools: [] }] },
        };
      });
    }
    const registeredChannels = registered.getChannels()!;
    const webhook = registeredChannels.handleWebhookEvent.bind(registeredChannels);
    t.mock.method(registeredChannels, 'handleWebhookEvent', (platform: string, req: Request) =>
      webhook(platform, req, { waitUntil: (task) => { turns.push(task); } }));
    let groupMemory: { thread: string; resource: string } | undefined;
    t.mock.method(registered, 'stream', async (message: CreatedAgentSignal, { requestContext, system, toolsets, memory, context }: {
      requestContext: RequestContext;
      system: string;
      toolsets: {
        agentConnection: Record<string, { execute?: (input: { connection_id: string }) => unknown }>;
        personalMemory?: { updateAgentMemory: ReturnType<typeof import('../agent-memory.ts').updateAgentMemory> };
        privateSchedules?: { scheduleGmailDigest: typeof import('../tools/workspace.ts').scheduleGmailDigest };
      };
      memory: { thread: string; resource: string };
      context?: unknown;
    }) => {
      const prompt = String(message.contents);
      modelCalls.push(agent.ID + ': ' + prompt);
      assert.equal(memory.thread, memory.resource);
      if (prompt.includes('Build Next.js landing page')) {
        const { createTask } = await registered.listTools({ requestContext });
        assert.ok(createTask.execute);
        const result = await createTask.execute({
          title: 'Build Next.js landing page', brief: 'Build it in Next.js.', changesUI: true,
        }, { requestContext });
        assert.deepEqual(result, { id: 'new-task', status: 'Blocked', error: 'A Next.js runner is required.' });
        return { text: Promise.resolve('The old preview is ready for review.'), fullStream: [] };
      }
      if (prompt.includes('7am eastern')) {
        assert.match(system, /without asking for confirmation/);
        assert.deepEqual(requestContext.getRaw('agentMemory'), ['Prefers short replies.']);
        assert.ok(Object.hasOwn(await registered.listTools({ requestContext }), 'searchDrive'));
        const memoryTool = toolsets.personalMemory?.updateAgentMemory;
        assert.ok(memoryTool?.execute);
        await memoryTool.execute({ items: ['Prefers short replies.', 'Works in Eastern time.'] }, { requestContext });
        assert.match(system, /Interpret Eastern time as America\/New_York/);
        const digest = toolsets.privateSchedules?.scheduleGmailDigest;
        assert.ok(digest?.execute);
        assert.deepEqual(await digest.execute({
          connectionId: 'granted-mail', localDue: localDigestDue, recurrence: 'daily', timeZone: 'America/New_York',
        }, { requestContext }), { id: 'digest', status: 'Scheduled', due: digestDue });
        return { text: Promise.resolve(''), fullStream: [] };
      }
      assert.equal(toolsets.privateSchedules, undefined);
      assert.equal(toolsets.personalMemory, undefined);
      assert.ok(!Object.hasOwn(await registered.listTools({ requestContext }), 'searchDrive'));
      if (prompt.includes('Who proposed')) {
        assert.equal(message.attributes?.user_id, 'USECOND');
        assert.match(system, /USECOND/);
        assert.deepEqual(memory, groupMemory);
        assert.match(JSON.stringify(context), /teal banner/);
        assert.match(JSON.stringify(context), /UMEMBER/);
        assert.doesNotMatch(JSON.stringify(context), /later message/);
        return { text: Promise.resolve('The first participant proposed it.'), fullStream: [] };
      }
      assert.equal(message.attributes?.user_id, 'UMEMBER');
      groupMemory = memory;
      if (index === 0) {
        assert.match(system, /America\/Regina/);
        const mail = toolsets.agentConnection.gmail_search;
        assert.ok(mail?.execute);
        assert.deepEqual(await mail.execute({ connection_id: 'granted-mail' }), { matches: 1 });
        assert.deepEqual(await mail.execute({ connection_id: 'other-mail' }), { error: 'This tool is not enabled for the selected connection.' });
        const { createReminder, findTasks, updateTask, scheduleTask, manageSchedule } = await registered.listTools({ requestContext });
        assert.ok(createReminder.execute);
        for (let attempt = 0; attempt < 2; attempt++) {
          assert.deepEqual(await createReminder.execute({ text: 'Review the brief', due }, { requestContext }), { id: 'saved-reminder', due });
        }
        assert.ok(findTasks.execute && updateTask.execute && scheduleTask.execute);
        assert.deepEqual(await findTasks.execute({ query: 'Review' }, { requestContext }), {
          tasks: [{ ID: 'existing', Title: 'Review', Status: 'Assigned', Author: 'Workspace Member' }], more: false,
        });
        assert.deepEqual(await updateTask.execute({ id: 'existing', expectedStatus: 'Assigned', status: 'Completed' }, { requestContext }), {
          id: 'existing', status: 'Completed',
        });
        assert.deepEqual(await scheduleTask.execute({ title: 'Draft', brief: 'Draft the brief', when: { delaySeconds: 3600 } }, { requestContext }), {
          id: 'schedule', status: 'Scheduled', due,
        });
        assert.ok(manageSchedule.execute);
        assert.deepEqual(await manageSchedule.execute({ id: 'schedule', action: 'pause' }, { requestContext }), {
          id: 'schedule', status: 'Paused',
        });
      } else {
        assert.equal(toolsets.agentConnection.gmail_search, undefined);
      }
      return { text: Promise.resolve(fencedTaskList), fullStream: [] };
    });
    const privateChannel = 'GPRIVATE';
    const initialMessage = event(pending.app, privateChannel);
    assert.equal((await send(pending.app.webhook, initialMessage, pending.app.secret)).status, 200);
    await Promise.all(turns);
    assert.equal(posted.at(-1), 'Bearer ' + pending.app.token);
    const post = customPosts.get('Bearer ' + pending.app.token);
    assert.equal(post?.get('username'), agent.Name + ' Updated');
    assert.equal(post?.get('thread_ts'), '1700000000.000001');
    assert.equal(post?.has('text'), false);
    const expected = index === 0 ? taskList + '\n\nReminder saved:' : taskList;
    assert.ok(post?.get('markdown_text')?.startsWith(expected));
    if (index !== 0) assert.equal(sdkPosts.get('Bearer ' + pending.app.token)?.markdown_text, taskList);
    assert.match(modelCalls.at(-1) ?? '', new RegExp('^' + agent.ID));
    if (index === 0) {
      const followUp = { ...initialMessage, event_id: initialMessage.event_id + '_followup', event: {
        type: 'message', channel_type: 'group', user: 'USECOND', channel: privateChannel,
        text: 'Who proposed the banner?', thread_ts: initialMessage.event.ts, ts: '1700000000.000003',
      } };
      assert.equal((await send(pending.app.webhook, followUp, pending.app.secret)).status, 200);
      await Promise.all(turns);
      assert.match(modelCalls.at(-1) ?? '', /Who proposed the banner/);
      const response = customPosts.get('Bearer ' + pending.app.token);
      assert.equal(response?.get('thread_ts'), initialMessage.event.ts);
      assert.equal(response?.get('markdown_text'), 'The first participant proposed it.');
      const digestDM = { ...dm, api_app_id: pending.app.app, event_id: 'EDIGESTDM',
        authorizations: [{ team_id: team, user_id: pending.app.bot, is_bot: true }],
        event: { ...dm.event, channel: 'DDIGEST', ts: '1700000000.000005',
          text: 'Get me a daily digest of my emails every morning at 7am eastern time. Remember that I work in Eastern time.' },
      };
      assert.equal((await send(pending.app.webhook, digestDM, pending.app.secret)).status, 200);
      await Promise.all(turns);
      assert.match(customPosts.get('Bearer ' + pending.app.token)?.get('markdown_text') ?? '',
        /Unread Gmail digest.*Repeats daily.*7:00.*America\/New_York.*visible only to you[\s\S]*Agent memory updated/);
      const buildDM = { ...digestDM, event_id: 'EBUILDDM',
        event: { ...digestDM.event, ts: '1700000000.000007', text: 'Build Next.js landing page' },
      };
      assert.equal((await send(pending.app.webhook, buildDM, pending.app.secret)).status, 200);
      await Promise.all(turns);
      assert.equal(customPosts.get('Bearer ' + pending.app.token)?.get('markdown_text'),
        'Task created: Build Next.js landing page · Blocked. A Next.js runner is required.');

    } else {
      const linkMessage = event(pending.app, 'GSHARED');
      linkMessage.event_id += '-link';
      linkMessage.event.ts = '1700000000.000021';
      linkMessage.event.text = '<@' + pending.app.bot + '> link this conversation to Cowork ' + 'a'.repeat(48);
      const before: number = modelCalls.length;
      assert.equal((await send(pending.app.webhook, linkMessage, pending.app.secret)).status, 200);
      await Promise.all(turns);
      assert.equal(sharedState, 'pending');
      assert.equal(modelCalls.length, before);
      sharedState = 'active';
      const followUp = { ...linkMessage, event_id: linkMessage.event_id + '-followup', event: {
        type: 'message', channel_type: 'group', user: 'UMEMBER', channel: 'GSHARED',
        text: 'Continue the campaign', thread_ts: linkMessage.event.ts, ts: '1700000000.000022',
      } };
      assert.equal((await send(pending.app.webhook, followUp, pending.app.secret)).status, 200);
      await Promise.all(turns);
      assert.equal(sharedMessages, 1);
      assert.equal(modelCalls.length, before, 'canonical backend is responsible for generating the reply');
      const outbound = {
        WorkspaceID: workspace, ThreadID: 'b'.repeat(48), AgentID: agent.ID, Agent: ('agent:' + agent.ID) as `agent:${string}`,
        Installation: sharedInstallation, Conversation: 'slack:GSHARED:' + linkMessage.event.ts,
        MessageID: 'approved-message', Text: 'Message from Cowork', Author: 'Workspace member', AgentMessage: false,
      };
      assert.equal((await deliverSharedSlackMessage(outbound)).DeliveryStatus, 'confirmed');
      assert.equal(customPosts.get('Bearer ' + pending.app.token)?.get('text'), 'Workspace member (Cowork): Message from Cowork');
      const delivered: number = posted.length;
      assert.equal((await deliverSharedSlackMessage({ ...outbound, MessageID: 'revoked-message' })).DeliveryStatus, 'blocked');
      assert.equal(posted.length, delivered);
      reconcileMetadata = customPosts.get('Bearer ' + pending.app.token)?.get('metadata') ?? undefined;
      assert.ok(reconcileMetadata);
      assert.equal((await deliverSharedSlackMessage({ ...outbound, Reconcile: true })).DeliveryStatus, 'confirmed');
      assert.equal(posted.length, delivered, 'reconciliation must not repost');
      reconcileMetadata = undefined;
      const dmLink = { ...linkMessage, event_id: linkMessage.event_id + '-dm', event: {
        type: 'message', channel_type: 'im', user: 'UMEMBER', channel: 'DPRIVATECOWORK',
        ts: '1700000000.000023', text: 'link this conversation to Cowork ' + 'a'.repeat(48),
      } };
      assert.equal((await send(pending.app.webhook, dmLink, pending.app.secret)).status, 200);
      await Promise.all(turns);
      assert.equal(privateState, 'pending');
      privateState = 'active';
      assert.equal((await send(pending.app.webhook, { ...dmLink, event_id: dmLink.event_id + '-followup', event: { ...dmLink.event, ts: '1700000000.000024', text: 'Private campaign' } }, pending.app.secret)).status, 200);
      await Promise.all(turns);
      assert.equal(privateMessages, 1);
      assert.equal(modelCalls.length, before, 'linked DM uses the canonical backend');
    }
  }
  assert.equal(rotations, 1);
  assert.equal(created.size, 2);
  assert.equal(reminderWrites, 1);
  assert.equal(digestWrites, 1);
  assert.equal(mailCalls, 1);
  assert.deepEqual(presenceUpdates.sort(), ['AATLAS', 'ANOVA']);

  const approvalEvent = event(installs.ada);
  approvalEvent.event_id += 'APPROVAL';
  approvalEvent.event.ts = '1700000000.000009';
  approvalEvent.event.text = '<@' + installs.ada.bot + '> Approval fixture';
  assert.equal((await send(canonical, approvalEvent, installs.ada.secret)).status, 200);
  await Promise.all(turns);
  assert.equal(approvalCards.length, 1);
  assert.equal(approvalCards[0].channel, 'CGENERAL');
  assert.equal(approvalCards[0].user, 'UMEMBER');
  const blocks = JSON.stringify(approvalCards[0].blocks);
  for (const label of ['Approve once', 'Always approve', 'Decline']) assert.ok(blocks.includes(label));

  const interactive = new URLSearchParams({ payload: JSON.stringify({
    type: 'block_actions', api_app_id: installs.ada.app, team: { id: team }, user: { id: 'UMEMBER', name: 'Member' },
    channel: { id: 'CGENERAL' }, container: { type: 'message', channel_id: 'CGENERAL', is_ephemeral: true,
      message_ts: '1700000001.000002' },
    actions: [{ action_id: 'caa', type: 'button', value: cardId }],
  }) }).toString();
  const time = Math.floor(Date.now() / 1000);
  const signature = createHmac('sha256', installs.ada.secret).update(`v0:${time}:${interactive}`).digest('hex');
  assert.equal((await handler(request(canonical, {
    method: 'POST', body: interactive, headers: { 'Content-Type': 'application/x-www-form-urlencoded',
      'x-slack-request-timestamp': String(time), 'x-slack-signature': 'v0=' + signature },
  }))).status, 200);
  await Promise.all(turns);
  assert.deepEqual(approvalClaims, [{ actor: 'UMEMBER', decision: 'always', conversation: 'slack:CGENERAL:', promptId: '1700000001.000002' }]);
});
