import { AsyncLocalStorage } from 'node:async_hooks';
import { createCipheriv, createDecipheriv, createHash, randomBytes } from 'node:crypto';
import { resolve } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { coworkStateDir } from '../../state.ts';
import { createSlackAdapter, SlackFormatConverter, type SlackAdapter } from '@chat-adapter/slack';
import { verifySlackRequest } from '@chat-adapter/slack/webhook';
import { MemoryStateAdapter } from '@chat-adapter/state-memory';
import { createClient } from '@libsql/client';
import type { Mastra } from '@mastra/core';
import type { ActionChannelHandler, ChannelConfig, ChannelHandler } from '@mastra/core/channels';
import { channelAgentInstance, recordSlackApprovalPrompt, resolveChannelApproval, respondFromChannel, saveSlackMessage, sharedSlackOperation, type ChannelActor, type ChannelMessage, type SlackAgentKey } from './tools.ts';
import { readApprovalAction, toolApprovalCard, type ChannelApprovalCard } from './tool-approvals.ts';
import { Hono, type Context } from 'hono';
import { bodyLimit } from 'hono/body-limit';
import { deleteCookie, getCookie, setCookie } from 'hono/cookie';
import { channelAgents, channelAgentIds, roleAgentId, type ChannelAgent } from './agents.ts';
import { workspaceAgentRole, type Role } from '../agents/roles.ts';
import { checkChatScope } from '../classifiers/agent-request.ts';
import { guardrailReply } from '../guardrails/feedback.ts';
import { conversationContext } from '../guardrails/input.ts';
import { inChannelThread, participantMessage, sharedChannelMemory } from '../memory/multi-user-thread.ts';
import { channelReplyGuidance, normalizeChannelReply } from './format.ts';
import { CoworkTelegramAdapter, handleTelegramAction, handleTelegramCommand, handleTelegramMessage, telegramInstallationId } from './telegram.ts';

const settingsPath = '/settings?section=channels';
const callbackSuffix = '/oauth/callback';
const cookieName = 'cowork_slack_state';
const completionCookie = 'cowork_slack_completion';
const oauthLifetime = 15 * 60;
const slackFormat = new SlackFormatConverter();
const slackMarkdownLimit = 12_000;
const slackEmailScope = 'users:read.email';
const scopes = 'app_mentions:read,chat:write,chat:write.customize,channels:history,channels:read,groups:history,groups:read,im:history,im:read,mpim:history,mpim:read,users:read,' + slackEmailScope;

type OAuthResult = {
  access_token?: string; token_type?: string; bot_user_id?: string;
  app_id?: string; team?: { id?: string; name?: string }; is_enterprise_install?: boolean;
};

function slackWorkerSettings() {
  const secret = process.env.MASTRA_ENCRYPTION_KEY?.trim();
  const url = URL.parse(process.env.COWORK_PUBLIC_URL ?? '');
  if (!secret || secret.length < 32 || url?.protocol !== 'https:' || url.username || url.password) return;
  return {
    origin: url.origin,
    encryptionKey: createHash('sha256').update('cowork-slack-oauth\0').update(secret).digest(),
  };
}

const workerSettings = slackWorkerSettings();

function encrypt(token: string, id: string) {
  const iv = randomBytes(12);
  const cipher = createCipheriv('aes-256-gcm', workerSettings!.encryptionKey, iv);
  cipher.setAAD(Buffer.from(id));
  const ciphertext = Buffer.concat([cipher.update(token, 'utf8'), cipher.final()]);
  return Buffer.concat([iv, cipher.getAuthTag(), ciphertext]).toString('base64');
}

function decrypt(encrypted: string, id: string) {
  const bytes = Buffer.from(encrypted, 'base64');
  const cipher = createDecipheriv('aes-256-gcm', workerSettings!.encryptionKey, bytes.subarray(0, 12));
  cipher.setAAD(Buffer.from(id));
  cipher.setAuthTag(bytes.subarray(12, 28));
  return Buffer.concat([cipher.update(bytes.subarray(28)), cipher.final()]).toString('utf8');
}

class SlackRateLimit extends Error {
  readonly retrySeconds: number;
  constructor(retrySeconds: number) { super('Slack rate limited the request.'); this.retrySeconds = retrySeconds; }
}

async function slackApi<T>(method: string, data: Record<string, string>, token?: string, timeout = 10_000) {
  const response = await fetch(`https://slack.com/api/${method}`, {
    method: 'POST',
    headers: token ? { Authorization: 'Bearer ' + token } : undefined,
    body: new URLSearchParams(data),
    signal: AbortSignal.timeout(timeout),
  });
  if (response.status === 429) throw new SlackRateLimit(Math.max(1, Number(response.headers.get('retry-after')) || 60));
  if (!response.ok) throw new Error('Slack API unavailable.');
  return await response.json() as T & { ok?: boolean; error?: string };
}

function configuration(agent: ChannelAgent | '') {
  const prefix = agent ? `SLACK_${agent.toUpperCase()}_` : 'SLACK_';
  const clientId = process.env[prefix + 'CLIENT_ID']?.trim();
  const clientSecret = process.env[prefix + 'CLIENT_SECRET']?.trim();
  const signingSecret = process.env[prefix + 'SIGNING_SECRET']?.trim();
  const appId = process.env[prefix + 'APP_ID']?.trim();
  if (!clientId || !clientSecret || !signingSecret || !appId || !workerSettings) return;
  return {
    clientId, clientSecret, signingSecret, appId,
    callbackUrl: workerSettings.origin + eventBase(agent) + callbackSuffix,
    agent,
    name: agent ? channelAgents[agent].name : 'Cowork',
  };
}

function eventBase(agent: ChannelAgent | '') {
  return '/integrations/slack' + (agent ? '/' + agent : '');
}

const url = `file:${resolve(coworkStateDir, 'slack-oauth.db')}`;
let database: ReturnType<typeof createClient> | undefined;

function slackDatabase() {
  return database ??= createClient({ url });
}

let ready: Promise<unknown> | undefined;

function initialize() {
  ready ??= slackDatabase().batch([
    `CREATE TABLE IF NOT EXISTS cowork_slack_installations (
      workspace TEXT PRIMARY KEY, team_id TEXT UNIQUE NOT NULL, team_name TEXT NOT NULL,
      bot_user TEXT NOT NULL, bot_token TEXT NOT NULL, role TEXT NOT NULL,
      installation_id TEXT NOT NULL, installed_at INTEGER NOT NULL
    )`,
    `CREATE TABLE IF NOT EXISTS cowork_slack_oauth (
      workspace TEXT PRIMARY KEY, nonce TEXT UNIQUE NOT NULL, role TEXT NOT NULL, expires INTEGER NOT NULL
    )`,
    `CREATE TABLE IF NOT EXISTS cowork_slack_agent_installations (
      agent TEXT NOT NULL, workspace TEXT NOT NULL, team_id TEXT NOT NULL, team_name TEXT NOT NULL,
      bot_user TEXT NOT NULL, bot_token TEXT NOT NULL, role TEXT NOT NULL,
      installation_id TEXT UNIQUE NOT NULL, installed_at INTEGER NOT NULL,
      PRIMARY KEY (agent, workspace), UNIQUE (agent, team_id)
    )`,
    `CREATE TABLE IF NOT EXISTS cowork_slack_agent_oauth (
      agent TEXT NOT NULL, workspace TEXT NOT NULL, nonce TEXT UNIQUE NOT NULL,
      role TEXT NOT NULL, expires INTEGER NOT NULL, PRIMARY KEY (agent, workspace)
    )`,
    `CREATE TABLE IF NOT EXISTS cowork_slack_configuration (
      workspace TEXT PRIMARY KEY, team_id TEXT UNIQUE NOT NULL, tokens TEXT NOT NULL
    )`,
    `CREATE TABLE IF NOT EXISTS cowork_slack_managed_apps (
      id TEXT PRIMARY KEY, workspace TEXT NOT NULL, agent TEXT NOT NULL,
      team_id TEXT NOT NULL, app_id TEXT UNIQUE NOT NULL, name TEXT NOT NULL, credentials TEXT NOT NULL,
      verified INTEGER NOT NULL DEFAULT 0,
      UNIQUE (workspace, agent)
    )`,
    'CREATE TABLE IF NOT EXISTS cowork_slack_presence (app_id TEXT PRIMARY KEY)',
    'CREATE TABLE IF NOT EXISTS cowork_slack_interactivity (app_id TEXT PRIMARY KEY)',
    'CREATE TABLE IF NOT EXISTS cowork_slack_migrations (version INTEGER PRIMARY KEY)',
    `INSERT OR IGNORE INTO cowork_slack_agent_installations
      SELECT '', workspace, team_id, team_name, bot_user, bot_token, role, installation_id, installed_at
      FROM cowork_slack_installations WHERE NOT EXISTS (SELECT 1 FROM cowork_slack_migrations WHERE version = 1)`,
    `INSERT OR IGNORE INTO cowork_slack_agent_oauth
      SELECT '', workspace, nonce, role, expires FROM cowork_slack_oauth
      WHERE NOT EXISTS (SELECT 1 FROM cowork_slack_migrations WHERE version = 1)`,
    'DELETE FROM cowork_slack_installations WHERE NOT EXISTS (SELECT 1 FROM cowork_slack_migrations WHERE version = 1)',
    'DELETE FROM cowork_slack_oauth WHERE NOT EXISTS (SELECT 1 FROM cowork_slack_migrations WHERE version = 1)',
    'INSERT OR IGNORE INTO cowork_slack_migrations VALUES (1)',
    `CREATE TABLE IF NOT EXISTS cowork_slack_lifecycle (
      id TEXT PRIMARY KEY, workspace TEXT NOT NULL, agent TEXT NOT NULL, installation TEXT NOT NULL,
      state TEXT NOT NULL, kind TEXT NOT NULL, reason TEXT NOT NULL, occurred_at INTEGER NOT NULL, sent INTEGER NOT NULL DEFAULT 0
    )`,
    `INSERT OR IGNORE INTO cowork_slack_lifecycle(id,workspace,agent,installation,state,kind,reason,occurred_at)
      SELECT installation_id || ':connected',workspace,agent,installation_id,'connected','migrated','',installed_at
      FROM cowork_slack_agent_installations WHERE NOT EXISTS (SELECT 1 FROM cowork_slack_migrations WHERE version=2)`,
    'INSERT OR IGNORE INTO cowork_slack_migrations VALUES (2)',
  ], 'write').catch((error: unknown) => { ready = undefined; throw error; });
  return ready;
}

type SlackApp = Omit<NonNullable<ReturnType<typeof configuration>>, 'agent'> & {
  agent: SlackAgentKey;
  id?: string;
  workspace?: string;
  team?: string;
};
type SlackDelivery = {
  request: Request;
  settings: SlackApp;
  installationId: string;
  workspace: string;
  team: string;
  botUser: string;
  token: string;
  mention: boolean;
};
const delivery = new AsyncLocalStorage<SlackDelivery>();
const configuredApps = new Map<ChannelAgent | '', NonNullable<ReturnType<typeof configuration>>>();
for (const agent of ['', ...channelAgentIds] as const) {
  const config = configuration(agent);
  if (config && ![...configuredApps.values()].some(({ appId }) => appId === config.appId)) {
    configuredApps.set(agent, config);
  }
}

class ChannelState extends MemoryStateAdapter {
  // Keep subscriptions and message deduplication independent per installation.
  private installationKey(key: string) {
    const installation = delivery.getStore()?.installationId ?? telegramInstallationId();
    if (!installation) throw new Error('Channel installation context is unavailable.');
    return installation + ':' + key;
  }

  override subscribe(threadId: string) {
    return super.subscribe(this.installationKey(threadId));
  }

  override unsubscribe(threadId: string) {
    return super.unsubscribe(this.installationKey(threadId));
  }

  override isSubscribed(threadId: string) {
    return super.isSubscribed(this.installationKey(threadId));
  }

  override setIfNotExists(key: string, value: unknown, ttlMs?: number) {
    return super.setIfNotExists(this.installationKey(key), value, ttlMs);
  }
}

export function workspaceChannelConfig(role: Role): ChannelConfig {
  const workspaceRole = workspaceAgentRole(role);
  const settings = [...configuredApps.values()].find(({ agent }) => !agent || workspaceAgentRole(channelAgents[agent].role) === workspaceRole);
  const slack = settings || workerSettings ? createSlackAdapter({
    // Explicit OAuth configuration keeps Chat SDK in installation-provider mode.
    clientId: settings?.clientId ?? 'cowork-managed',
    // The Cowork webhook verifies the exact request against the receiving app's
    // signing secret before handing it to the agent's channel.
    webhookVerifier: (request) => delivery.getStore()?.request === request,
    installationProvider: {
      async getInstallation(team, enterprise) {
        const event = delivery.getStore();
        return !enterprise && event?.team === team
          ? { botToken: event.token, botUserId: event.botUser }
          : null;
      },
    },
  }) : undefined;
  const handle: ChannelHandler = async (thread, message, defaultHandler, context) => {
    const event = delivery.getStore();
    if (!event) return handleTelegramMessage(thread, message, defaultHandler, context);
    const { mastra } = context;
    if (!slack || !mastra) return;
    const memory = sharedChannelMemory({ Channel: 'slack', WorkspaceID: event.workspace,
      Installation: event.installationId, Agent: event.settings.agent, Conversation: thread.id });
    await inChannelThread(memory.thread, () => handleSlackMessage(mastra, workspaceRole, slack, thread, message));
  };
  const handleAction: ActionChannelHandler = async (action, defaultHandler, context) => {
    const event = delivery.getStore();
    if (!event) return handleTelegramAction(action, defaultHandler, context);
    if (slack && context.mastra) await handleSlackApproval(context.mastra, slack, action, event);
  };
  return {
    adapters: { ...(slack && { slack }), telegram: new CoworkTelegramAdapter() },
    state: new ChannelState(),
    chatOptions: { concurrency: 'concurrent' },
    tools: false,
    handlers: {
      onDirectMessage: handle, onMention: handle, onSubscribedMessage: handle,
      onMessage: async (thread, message, defaultHandler, context) => {
        if (delivery.getStore()) {
          if ((message.raw as { thread_ts?: string })?.thread_ts) await handle(thread, message, defaultHandler, context);
        } else {
          await handleTelegramMessage(thread, message, defaultHandler, context);
        }
      }, onSlashCommand: handleTelegramCommand, onAction: handleAction,
    },
  };
}

export function createSlackHandler(mastra: Mastra, liveModel: boolean) {
  startSlackLifecycle();
  const app = new Hono();
  for (const agent of ['', ...channelAgentIds] as const) {
    const apiPath = '/api/slack' + (agent ? '/' + agent : '');
    app.use(apiPath, bodyLimit({ maxSize: 4096 }));
    const config = configuredApps.get(agent);
    if (config) {
      createIntegration(app, mastra, config, apiPath, liveModel);
      continue;
    }
    app.get(apiPath, async (c) => {
      c.header('Cache-Control', 'no-store');
      const workspace = await slackWorkspace(mastra, c.req.header('cookie'));
      return workspace instanceof Response ? workspace : c.json({ available: false, status: 'disconnected' });
    });
  }
  registerManagedSlack(app, mastra, liveModel, workerSettings?.origin);
  app.onError((_error, c) => {
    console.error('Cowork Slack integration request failed.');
    const agent = channelAgentIds.find((id) => c.req.path === eventBase(id) + callbackSuffix);
    const outcome = c.req.path.startsWith('/integrations/slack/managed/') ? 'unmatched' : 'retry';
    return c.req.path.endsWith(callbackSuffix)
      ? c.redirect(settingsPath + (agent ? '&agent=' + agent : '') + '&slack=' + outcome, 303)
      : c.json({ error: 'Cowork could not complete the Slack request. Try again shortly.' }, 502);
  });
  return app.fetch;
}

function createIntegration(app: Hono, mastra: Mastra, settings: NonNullable<ReturnType<typeof configuration>>, apiPath: string, liveModel: boolean) {
  const agentId = settings.agent;
  const callbackPath = eventBase(agentId) + callbackSuffix;
  const eventsPath = eventBase(agentId) + '/events';
  const cookieOptions = { path: callbackPath, secure: true, httpOnly: true, sameSite: 'Lax' } as const;
  const returnURL = settingsPath + (agentId ? '&agent=' + agentId : '');
  const changes = new Set<string>();

  app.on(['GET', 'POST'], apiPath, async (c) => {
    c.header('Cache-Control', 'no-store');
    const workspace = await slackWorkspace(mastra, c.req.header('cookie'));
    if (workspace instanceof Response) return workspace;
    await initialize();
    if (c.req.method === 'GET') {
      const { rows: [row] } = await slackDatabase().execute({
        sql: 'SELECT team_id, team_name FROM cowork_slack_agent_installations WHERE workspace = ? AND agent = ?', args: [workspace.id, agentId],
      });
      return c.json(row
        ? { available: liveModel, status: 'active', team: row.team_name, teamId: row.team_id, appId: settings.appId }
        : { available: liveModel, status: 'disconnected' });
    }
    if (!workspace.owner) return c.json({ error: 'Workspace administrator access required.' }, 403);
    if (c.req.header('content-type')?.split(';', 1)[0] !== 'application/json') return c.json({ error: 'Invalid request.' }, 415);
    const input = await c.req.json<{ action?: string } | null>().catch(() => null);
    if (input?.action !== 'connect' && input?.action !== 'disconnect') return c.json({ error: 'Invalid Slack action.' }, 400);
    if (changes.has(workspace.id)) return c.json({ error: 'A Slack update is in progress. Try again shortly.' }, 409);
    changes.add(workspace.id);
    try {
      const { rows: [row] } = await slackDatabase().execute({
        sql: 'SELECT installation_id, bot_token FROM cowork_slack_agent_installations WHERE workspace = ? AND agent = ?', args: [workspace.id, agentId],
      });
      if (input.action === 'disconnect') {
        await slackDatabase().execute({ sql: 'DELETE FROM cowork_slack_agent_oauth WHERE workspace = ? AND agent = ?', args: [workspace.id, agentId] });
        if (row) {
          const id = String(row.installation_id);
          const result = await slackApi('apps.uninstall', oauthCredentials(settings), decrypt(String(row.bot_token), id));
          if (!result.ok && !['token_revoked', 'account_inactive', 'invalid_auth', 'not_authed'].includes(result.error ?? '')) {
            return c.json({ error: 'Slack could not remove this agent. Try again or remove the app in Slack.' }, 502);
          }
          await removeSlackInstallation(id, 'administrator_disconnected');
        }
        return c.json({ available: liveModel, status: 'disconnected' });
      }
      if (row) return c.json({ error: 'Slack is already connected.' }, 409);
      if (!liveModel) return c.json({ error: 'The Cowork agent is unavailable on this deployment.' }, 503);
      const nonce = randomBytes(32).toString('hex');
      await slackDatabase().batch([
        { sql: 'DELETE FROM cowork_slack_agent_oauth WHERE expires <= ?', args: [Date.now()] },
        { sql: 'INSERT OR REPLACE INTO cowork_slack_agent_oauth VALUES (?, ?, ?, ?, ?)',
          args: [agentId, workspace.id, nonce, agentId ? channelAgents[agentId].role : workspace.role, Date.now() + oauthLifetime * 1000] },
      ], 'write');
      const query = new URLSearchParams({ client_id: settings.clientId, scope: scopes, redirect_uri: settings.callbackUrl, state: nonce });
      const { rows: [existing] } = await slackDatabase().execute({
        sql: 'SELECT team_id FROM cowork_slack_agent_installations WHERE workspace = ? LIMIT 1', args: [workspace.id],
      });
      if (existing) query.set('team', String(existing.team_id));
      setCookie(c, cookieName, nonce, { ...cookieOptions, maxAge: oauthLifetime });
      return c.json({ authorizationUrl: 'https://slack.com/oauth/v2/authorize?' + query });
    } finally {
      changes.delete(workspace.id);
    }
  });

  app.get(callbackPath, async (c) => {
    c.header('Cache-Control', 'no-store');
    const finish = (outcome: string) => c.redirect(returnURL + '&slack=' + outcome, 303);
    const state = c.req.query('state');
    if (!state || state !== getCookie(c, cookieName)) return finish('retry');
    deleteCookie(c, cookieName, cookieOptions);
    await initialize();
    const { rows: [pending] } = await slackDatabase().execute({
      sql: 'DELETE FROM cowork_slack_agent_oauth WHERE nonce = ? AND agent = ? AND expires > ? RETURNING workspace, role', args: [state, agentId, Date.now()],
    });
    if (!pending) return finish('retry');
    if (c.req.query('error') === 'access_denied') return finish('canceled');
    const code = c.req.query('code');
    const workspace = String(pending.workspace);
    if (!code || changes.has(workspace)) return finish('retry');
    changes.add(workspace);
    try {
      const result = await slackApi<OAuthResult>('oauth.v2.access', { ...oauthCredentials(settings), code, redirect_uri: settings.callbackUrl });
      if (!result.ok || result.app_id !== settings.appId || result.is_enterprise_install ||
          !result.team?.id || !result.access_token || result.token_type !== 'bot' || !result.bot_user_id) return finish('retry');
      return finish(await saveInstallation(agentId, workspace, String(pending.role), result as InstalledOAuth) ? 'connected' : 'conflict');
    } finally {
      changes.delete(workspace);
    }
  });

  const webhookPaths = agentId
    ? [eventsPath, `/api/agents/${roleAgentId(channelAgents[agentId].role)}/channels/slack/webhook`]
    : [eventsPath];
  app.on('POST', webhookPaths, bodyLimit({ maxSize: 1024 * 1024 }), (c) => receiveSlackEvent(c, settings, mastra, liveModel));
}

type InstalledOAuth = { team: { id: string; name?: string }; access_token: string; bot_user_id: string };

async function saveInstallation(agent: SlackAgentKey, workspace: string, role: string, result: InstalledOAuth) {
  const id = randomBytes(24).toString('hex');
  const [saved] = await slackDatabase().batch([{
    sql: `INSERT INTO cowork_slack_agent_installations
      SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?
      WHERE NOT EXISTS (
        SELECT 1 FROM cowork_slack_agent_installations
        WHERE (workspace = ? AND team_id <> ?) OR (team_id = ? AND workspace <> ?)
        UNION ALL SELECT 1 FROM cowork_slack_configuration
        WHERE (workspace = ? AND team_id <> ?) OR (team_id = ? AND workspace <> ?)
      ) ON CONFLICT DO NOTHING`,
    args: [agent, workspace, result.team.id, result.team.name || result.team.id, result.bot_user_id,
      encrypt(result.access_token, id), role, id, Date.now(), workspace, result.team.id, result.team.id, workspace,
      workspace, result.team.id, result.team.id, workspace],
  }, {
    sql: `INSERT OR IGNORE INTO cowork_slack_lifecycle(id,workspace,agent,installation,state,kind,reason,occurred_at)
      SELECT installation_id || ':connected',workspace,agent,installation_id,'connected','new','',installed_at
      FROM cowork_slack_agent_installations WHERE installation_id=?`, args:[id],
  }], 'write');
  void flushSlackLifecycle();
  return Boolean(saved.rowsAffected);
}

async function removeSlackInstallation(id:string, reason:string) {
  await slackDatabase().batch([{
    sql: `INSERT OR IGNORE INTO cowork_slack_lifecycle(id,workspace,agent,installation,state,kind,reason,occurred_at)
      SELECT installation_id || ':disconnected',workspace,agent,installation_id,'disconnected','',?,?
      FROM cowork_slack_agent_installations WHERE installation_id=?`,args:[reason,Date.now(),id],
  },{sql:'DELETE FROM cowork_slack_agent_installations WHERE installation_id=?',args:[id]}],'write');
  void flushSlackLifecycle();
}

let lifecycleFlushing=false;
async function flushSlackLifecycle() {
  if (!workerSettings || lifecycleFlushing) return;
  lifecycleFlushing=true;
  try {
    await initialize();
    const {rows}=await slackDatabase().execute('SELECT * FROM cowork_slack_lifecycle WHERE sent=0 ORDER BY occurred_at,id LIMIT 25');
    const key=process.env.MASTRA_ENCRYPTION_KEY?.trim() ?? '';
    const secret=createHash('sha256').update('cowork-slack-tools\0').update(key).digest('hex');
    for (const row of rows) {
      const response=await fetch('http://127.0.0.1:4000/internal/channel-tools/slack-lifecycle',{
        method:'POST', headers:{'Content-Type':'application/json',Authorization:'Bearer '+secret},
        body:JSON.stringify({WorkspaceID:row.workspace,Channel:'slack',Agent:row.agent,Installation:row.installation,SenderID:'lifecycle',
          Data:{State:row.state,Kind:row.kind,Reason:row.reason,At:new Date(Number(row.occurred_at)).toISOString()}}),
        signal:AbortSignal.timeout(5000),
      });
      if (!response.ok && response.status!==410) break;
      await slackDatabase().execute({sql:'UPDATE cowork_slack_lifecycle SET sent=1 WHERE id=?',args:[String(row.id)]});
    }
  } catch { // Keep outbox entries pending for the next worker poll.
  } finally { lifecycleFlushing=false; }
}
let lifecycleTimer:ReturnType<typeof setInterval>|undefined;
function startSlackLifecycle() {
  if (!workerSettings || lifecycleTimer) return;
  lifecycleTimer=setInterval(()=>void flushSlackLifecycle(),15000);
  lifecycleTimer.unref();
  void flushSlackLifecycle();
}

function oauthCredentials(settings: SlackApp) {
  return { client_id: settings.clientId, client_secret: settings.clientSecret };
}

type ManifestCredentials = { clientId: string; clientSecret: string; signingSecret: string };
type ConfigurationTokens = { access: string; refresh: string; expires: number };
type ManagedApp = SlackApp & { id: string; workspace: string; team: string; verified: boolean };
const managedChanges = new Set<string>();
const presenceRetryAt = new Map<string, number>();
const interactivityChecks = new Map<string, Promise<void>>();

function managedPath(id: string) {
  return '/integrations/slack/managed/' + id;
}

function managedApp(row: Record<string, unknown>, origin: string): ManagedApp {
  const id = String(row.id);
  const credentials = JSON.parse(decrypt(String(row.credentials), 'app:' + id)) as ManifestCredentials;
  return {
    ...credentials, id, agent: String(row.agent) as SlackAgentKey, workspace: String(row.workspace),
    team: String(row.team_id), appId: String(row.app_id), name: String(row.name), verified: Boolean(row.verified),
    callbackUrl: origin + managedPath(id) + callbackSuffix,
  };
}

function agentManifest(name: string, origin: string, id: string) {
  return JSON.stringify({
    display_information: { name, description: 'Chat with your Cowork agent in Slack.' },
    features: {
      bot_user: { display_name: name, always_online: true },
      app_home: { home_tab_enabled: false, messages_tab_enabled: true, messages_tab_read_only_enabled: false },
    },
    oauth_config: { redirect_urls: [origin + managedPath(id) + callbackSuffix], scopes: { bot: scopes.split(',') } },
    settings: {
      event_subscriptions: {
        request_url: origin + managedPath(id) + '/events',
        bot_events: ['app_mention', 'message.channels', 'message.groups', 'message.im', 'message.mpim', 'app_uninstalled'],
      },
      interactivity: { is_enabled: true, request_url: origin + managedPath(id) + '/events' },
      socket_mode_enabled: false, org_deploy_enabled: false, token_rotation_enabled: false,
    },
  });
}

class SlackSetupError extends Error {}

async function configurationToken(workspace: string, refreshInput: string) {
  const db = slackDatabase();
  const { rows: [stored] } = await db.execute({
    sql: 'SELECT team_id, tokens FROM cowork_slack_configuration WHERE workspace = ?', args: [workspace],
  });
  const saved = stored && JSON.parse(decrypt(String(stored.tokens), 'config:' + workspace)) as ConfigurationTokens;
  if (!refreshInput && saved && saved.expires > Date.now() + 60_000) {
    return { team: String(stored.team_id), token: saved.access };
  }
  const refresh = refreshInput || saved?.refresh;
  if (!refresh) throw new SlackSetupError('Enter a Slack app configuration refresh token.');
  const result = await slackApi<{ team_id?: string; token?: string; refresh_token?: string; exp?: number }>(
    'tooling.tokens.rotate', { refresh_token: refresh },
  );
  if (['invalid_refresh_token', 'invalid_auth', 'token_expired', 'token_revoked'].includes(result.error ?? '')) {
    if (!refreshInput) await db.execute({ sql: 'DELETE FROM cowork_slack_configuration WHERE workspace = ?', args: [workspace] });
    throw new SlackSetupError('The Slack configuration token expired or was revoked. Generate a fresh refresh token in Slack.');
  }
  if (!result.ok || !result.team_id || !result.token || !result.refresh_token || !result.exp) {
    throw new Error('Slack configuration token rotation failed.');
  }
  const { rows: [conflict] } = await db.execute({
    sql: `SELECT team_id FROM cowork_slack_agent_installations
      WHERE (workspace = ? AND team_id <> ?) OR (workspace <> ? AND team_id = ?)
      UNION ALL SELECT team_id FROM cowork_slack_managed_apps
      WHERE (workspace = ? AND team_id <> ?) OR (workspace <> ? AND team_id = ?) LIMIT 1`,
    args: [workspace, result.team_id, workspace, result.team_id, workspace, result.team_id, workspace, result.team_id],
  });
  if (conflict) throw new SlackSetupError('Use a refresh token for the Slack workspace linked to this Cowork workspace.');
  const savedTokens: ConfigurationTokens = { access: result.token, refresh: result.refresh_token, expires: result.exp * 1000 };
  const written = await db.execute({
    sql: `INSERT INTO cowork_slack_configuration VALUES (?, ?, ?)
      ON CONFLICT(workspace) DO UPDATE SET team_id = excluded.team_id, tokens = excluded.tokens
      ON CONFLICT(team_id) DO NOTHING`,
    args: [workspace, result.team_id, encrypt(JSON.stringify(savedTokens), 'config:' + workspace)],
  });
  if (!written.rowsAffected) throw new SlackSetupError('This Slack workspace is linked to another Cowork workspace.');
  return { team: result.team_id, token: result.token };
}

async function provisionSlackApp(workspace: string, agent: SlackAgentKey, name: string, origin: string, refresh: string, existing?: ManagedApp): Promise<ManagedApp> {
  if (Array.from(name).length > 35) throw new SlackSetupError('Slack app names can be up to 35 characters. Shorten this agent’s name in Cowork and try again.');
  const { team, token } = await configurationToken(workspace, refresh);
  if (existing?.name === name) {
    const exported = await slackApi<{ manifest?: { oauth_config?: { scopes?: { bot?: string[] } } } }>(
      'apps.manifest.export', { app_id: existing.appId }, token,
    );
    const botScopes = exported.manifest?.oauth_config?.scopes?.bot;
    if (!exported.ok || !exported.manifest || !botScopes) {
      throw new SlackSetupError('Slack could not load this app’s permissions. Check the Slack configuration token.');
    }
    if (!botScopes.includes(slackEmailScope)) {
      botScopes.push(slackEmailScope);
      const result = await slackApi('apps.manifest.update', { app_id: existing.appId, manifest: JSON.stringify(exported.manifest) }, token);
      if (!result.ok) throw new SlackSetupError('Slack could not update this app’s permissions. Check the Slack configuration token.');
    }
    return existing;
  }
  const id = existing?.id ?? randomBytes(24).toString('hex');
  const manifest = agentManifest(name, origin, id);
  if (existing) {
    const result = await slackApi('apps.manifest.update', { app_id: existing.appId, manifest }, token);
    if (!result.ok) throw new SlackSetupError('Slack could not update this app. Check the agent name and the Slack configuration token.');
    await slackDatabase().execute({ sql: 'UPDATE cowork_slack_managed_apps SET name = ? WHERE id = ?', args: [name, id] });
    return { ...existing, name };
  }
  const result = await slackApi<{ app_id?: string; credentials?: { client_id?: string; client_secret?: string; signing_secret?: string } }>(
    'apps.manifest.create', { manifest }, token,
  );
  const { client_id: clientId, client_secret: clientSecret, signing_secret: signingSecret } = result.credentials ?? {};
  if (!result.ok || !result.app_id || !clientId || !clientSecret || !signingSecret) {
    if (result.error === 'invalid_manifest') throw new SlackSetupError('Slack rejected the app configuration. Check that the agent name is valid in Slack.');
    throw new SlackSetupError('Slack could not create the app. Check that the configuration token can create apps in this workspace.');
  }
  const credentials = { clientId, clientSecret, signingSecret };
  await slackDatabase().execute({
    sql: 'INSERT INTO cowork_slack_managed_apps (id, workspace, agent, team_id, app_id, name, credentials) VALUES (?, ?, ?, ?, ?, ?, ?)',
    args: [id, workspace, agent, team, result.app_id, name, encrypt(JSON.stringify(credentials), 'app:' + id)],
  });
  return { ...credentials, id, workspace, agent, team, name, appId: result.app_id, verified: false,
    callbackUrl: origin + managedPath(id) + callbackSuffix };
}

async function enableManagedSlackPresence({ workspace, team, appId }: SlackApp) {
  if (!workspace || !team || (presenceRetryAt.get(appId) ?? 0) > Date.now() || managedChanges.has(workspace)) return;
  presenceRetryAt.set(appId, Date.now() + 30 * 60 * 1000);
  managedChanges.add(workspace);
  try {
    const { rows } = await slackDatabase().execute({
      sql: 'SELECT 1 FROM cowork_slack_presence WHERE app_id = ?', args: [appId],
    });
    if (!rows.length) {
      const config = await configurationToken(workspace, '').catch(() => undefined);
      if (config?.team !== team) return;
      const { ok, manifest } = await slackApi<{ manifest?: { features?: { bot_user?: { always_online?: boolean } } } }>(
        'apps.manifest.export', { app_id: appId }, config.token,
      );
      const bot = manifest?.features?.bot_user;
      if (!ok || !bot) return;
      if (!bot.always_online) {
        bot.always_online = true;
        const updated = await slackApi('apps.manifest.update', { app_id: appId, manifest: JSON.stringify(manifest) }, config.token);
        if (!updated.ok) return;
      }
      await slackDatabase().execute({ sql: 'INSERT OR IGNORE INTO cowork_slack_presence VALUES (?)', args: [appId] });
    }
    presenceRetryAt.set(appId, Infinity);
  } catch {
    console.warn('Cowork could not update Slack bot presence.');
  } finally {
    managedChanges.delete(workspace);
  }
}

async function enableManagedSlackInteractivity({ workspace, team, appId, id }: SlackApp) {
  if (!workspace || !team || !id || !workerSettings) return;
  const previous = interactivityChecks.get(appId);
  if (previous) return previous.catch(() => undefined);
  const attempt = (async () => {
    const { rows } = await slackDatabase().execute({
      sql: 'SELECT 1 FROM cowork_slack_interactivity WHERE app_id = ?', args: [appId],
    });
    if (rows.length) return;
    const config = await configurationToken(workspace, '');
    if (config.team !== team) throw new Error('Slack configuration belongs to another team.');
    const exported = await slackApi<{ manifest?: { settings?: { interactivity?: { is_enabled?: boolean; request_url?: string } } } }>(
      'apps.manifest.export', { app_id: appId }, config.token,
    );
    if (!exported.ok || !exported.manifest) throw new Error('Slack app configuration unavailable.');
    const current = exported.manifest.settings?.interactivity;
    const request_url = workerSettings.origin + managedPath(id) + '/events';
    if (!current?.is_enabled || current.request_url !== request_url) {
      (exported.manifest.settings ??= {}).interactivity = { ...current, is_enabled: true, request_url };
      const updated = await slackApi('apps.manifest.update', { app_id: appId, manifest: JSON.stringify(exported.manifest) }, config.token);
      if (!updated.ok) throw new Error('Could not enable Slack approvals.');
    }
    await slackDatabase().execute({ sql: 'INSERT OR IGNORE INTO cowork_slack_interactivity VALUES (?)', args: [appId] });
  })();
  interactivityChecks.set(appId, attempt);
  try { await attempt; }
  catch { console.warn('Cowork could not enable Slack approval buttons for this app.'); }
  finally { interactivityChecks.delete(appId); }
}

function registerManagedSlack(app: Hono, mastra: Mastra, liveModel: boolean, origin?: string) {
  const apiPath = '/api/slack/agents/:agent';
  const callbackPath = managedPath(':id') + callbackSuffix;
  const eventsPath = managedPath(':id') + '/events';
  const cookie = (path: string) => ({ path, secure: true, httpOnly: true, sameSite: 'Lax' } as const);
  const unavailable = { available: false, status: 'disconnected' };

  async function completeAuthorization(settings: ManagedApp, role: string, state: string, code: string) {
    const pending = await slackDatabase().execute({
      sql: 'DELETE FROM cowork_slack_agent_oauth WHERE nonce = ? AND workspace = ? AND agent = ? AND role = ? AND expires > ?',
      args: [state, settings.workspace, settings.agent, role, Date.now()],
    });
    if (!pending.rowsAffected) return 'expired';
    const result = await slackApi<OAuthResult>('oauth.v2.access', { ...oauthCredentials(settings), code, redirect_uri: settings.callbackUrl });
    if (!result.ok || result.app_id !== settings.appId || result.is_enterprise_install || !result.team?.id ||
        !result.access_token || result.token_type !== 'bot' || !result.bot_user_id) return 'rejected';
    if (result.team.id !== settings.team) return 'conflict';
    return await saveInstallation(settings.agent, settings.workspace, role, result as InstalledOAuth) ? 'connected' : 'conflict';
  }

  async function appForWebhook(id: string | undefined) {
    if (!id || !/^[a-f0-9]{48}$/.test(id) || !origin) return;
    await initialize();
    const { rows: [row] } = await slackDatabase().execute({ sql: 'SELECT * FROM cowork_slack_managed_apps WHERE id = ?', args: [id] });
    if (row) return managedApp(row, origin);
  }

  app.on(['GET', 'POST'], apiPath, bodyLimit({ maxSize: 4096 }), async (c) => {
    c.header('Cache-Control', 'no-store');
    const workspace = await slackWorkspace(mastra, c.req.header('cookie'));
    if (workspace instanceof Response) return workspace;
    const agent = workspace.agents?.find(({ ID }) => ID && ID === c.req.param('agent'));
    if (!agent || !Object.hasOwn(mastra.listAgents(), workspaceAgentRole(agent.Role))) return c.json({ error: 'Agent not found in this workspace.' }, 404);
    if (!origin) return c.req.method === 'GET' ? c.json(unavailable) : c.json({ error: 'Slack setup is unavailable on this deployment.' }, 503);
    const key: SlackAgentKey = `agent:${agent.ID}`;
    await initialize();
    const db = slackDatabase();
    const getApp = async () => {
      const { rows: [row] } = await db.execute({
        sql: 'SELECT * FROM cowork_slack_managed_apps WHERE workspace = ? AND agent = ?', args: [workspace.id, key],
      });
      if (row) return managedApp(row, origin);
    };
    const getInstallation = async () => {
      const { rows: [row] } = await db.execute({
        sql: 'SELECT * FROM cowork_slack_agent_installations WHERE workspace = ? AND agent = ?', args: [workspace.id, key],
      });
      return row;
    };
    if (c.req.method === 'GET') {
      const settings = await getApp();
      const installed = settings && await getInstallation();
      if (installed) return c.json({
        available: liveModel, status: 'active', team: installed.team_name, teamId: installed.team_id,
        appId: settings.appId, name: settings.name, needsVerification: !settings.verified,
      });
      const { rows } = await db.execute({ sql: 'SELECT 1 FROM cowork_slack_configuration WHERE workspace = ?', args: [workspace.id] });
      return c.json({ available: liveModel, status: 'disconnected', needsToken: !rows.length, setupOrigin: origin });
    }
    if (!workspace.owner) return c.json({ error: 'Workspace administrator access required.' }, 403);
    if (c.req.header('content-type')?.split(';', 1)[0] !== 'application/json') return c.json({ error: 'Invalid request.' }, 415);
    const input = await c.req.json<{ action?: string; refreshToken?: string } | null>().catch(() => null);
    if (input?.action !== 'connect' && input?.action !== 'disconnect' && input?.action !== 'complete') {
      return c.json({ error: 'Invalid Slack action.' }, 400);
    }
    const requestOrigin = c.req.header('origin');
    if (input.action !== 'disconnect' && requestOrigin && requestOrigin !== origin) {
      return c.json({ error: `Open Cowork at ${new URL(origin).host} to connect this agent to Slack.` }, 409);
    }
    const refresh = typeof input.refreshToken === 'string' ? input.refreshToken.trim() : '';
    if (refresh && !/^xoxe-[\w-]{1,1000}$/.test(refresh)) return c.json({ error: 'Enter the Slack app configuration refresh token that starts with xoxe-.' }, 400);
    if (managedChanges.has(workspace.id)) return c.json({ error: 'A Slack update is in progress. Try again shortly.' }, 409);
    managedChanges.add(workspace.id);
    try {
      const existing = await getApp();
      const installed = await getInstallation();
      if (input.action === 'complete') {
        const sealed = getCookie(c, completionCookie);
        deleteCookie(c, completionCookie, cookie(c.req.path));
        if (!existing || !sealed) return c.json({ outcome: 'expired' });
        let pending: { state: string; code: string };
        try {
          pending = JSON.parse(decrypt(sealed, 'oauth:' + existing.id));
        } catch {
          return c.json({ outcome: 'expired' });
        }
        if (installed) return c.json({ outcome: 'connected' });
        return c.json({ outcome: await completeAuthorization(existing, agent.Role, pending.state, pending.code) });
      }
      if (input.action === 'disconnect') {
        await db.execute({ sql: 'DELETE FROM cowork_slack_agent_oauth WHERE workspace = ? AND agent = ?', args: [workspace.id, key] });
        if (existing && installed) {
          const id = String(installed.installation_id);
          const result = await slackApi('apps.uninstall', oauthCredentials(existing), decrypt(String(installed.bot_token), id));
          if (!result.ok && !['token_revoked', 'account_inactive', 'invalid_auth', 'not_authed'].includes(result.error ?? '')) {
            return c.json({ error: 'Slack could not remove this agent. Try again or remove the app in Slack.' }, 502);
          }
          await removeSlackInstallation(id, 'administrator_disconnected');
        }
        return c.json({ available: liveModel, status: 'disconnected' });
      }
      if (installed) return c.json({ error: 'Slack is already connected.' }, 409);
      if (!liveModel) return c.json({ error: 'The Cowork agent is unavailable on this deployment.' }, 503);
      const { rows: [legacy] } = await db.execute({
        sql: `SELECT agent FROM cowork_slack_agent_installations WHERE workspace = ?
          AND ((agent IN ('ada', 'sam') AND role = ?) OR (agent = '' AND ? = ?)) LIMIT 1`,
        args: [workspace.id, agent.Role, workspace.role, agent.Role],
      });
      if (legacy) {
        return c.json({ error: 'Disconnect this agent’s existing Slack app in Messaging channels before connecting its named app.' }, 409);
      }
      const settings = await provisionSlackApp(workspace.id, key, agent.Name, origin, refresh, existing);
      const nonce = randomBytes(32).toString('hex');
      await db.batch([
        { sql: 'DELETE FROM cowork_slack_agent_oauth WHERE expires <= ?', args: [Date.now()] },
        { sql: 'INSERT OR REPLACE INTO cowork_slack_agent_oauth VALUES (?, ?, ?, ?, ?)',
          args: [key, workspace.id, nonce, agent.Role, Date.now() + oauthLifetime * 1000] },
      ], 'write');
      const query = new URLSearchParams({
        client_id: settings.clientId, scope: scopes, redirect_uri: settings.callbackUrl, state: nonce, team: settings.team,
      });
      setCookie(c, cookieName, nonce, { ...cookie(managedPath(settings.id) + callbackSuffix), maxAge: oauthLifetime });
      return c.json({ authorizationUrl: 'https://slack.com/oauth/v2/authorize?' + query });
    } catch (error) {
      if (error instanceof SlackSetupError) {
        console.warn('Cowork Slack setup was rejected:', error.message);
        return c.json({ error: error.message }, 422);
      }
      throw error;
    } finally {
      managedChanges.delete(workspace.id);
    }
  });

  app.get(callbackPath, async (c) => {
    c.header('Cache-Control', 'no-store');
    const settings = await appForWebhook(c.req.param('id'));
    if (!settings) return c.redirect(settingsPath + '&slack=unmatched', 303);
    const agentId = settings.agent.slice('agent:'.length);
    const finish = (outcome: string) => c.redirect(settingsPath + '&agent=' + encodeURIComponent(agentId) + '&slack=' + outcome, 303);
    const state = c.req.query('state');
    if (!state || state !== getCookie(c, cookieName)) return finish('expired');
    deleteCookie(c, cookieName, cookie(c.req.path));
    if (c.req.query('error') === 'access_denied') return finish('canceled');
    const code = c.req.query('code');
    if (!code || code.length > 1000) return finish('rejected');

    const workspace = await slackWorkspace(mastra, c.req.header('cookie'));
    if (workspace instanceof Response) {
      if (workspace.status !== 401) return finish('retry');
      // The cross-site return may arrive before Clerk can refresh its session JWT.
      // Keep the code in an encrypted, API-scoped cookie and finish from the signed-in app.
      setCookie(c, completionCookie, encrypt(JSON.stringify({ state, code }), 'oauth:' + settings.id), {
        ...cookie('/api/slack/agents/' + encodeURIComponent(agentId)), maxAge: oauthLifetime,
      });
      return finish('complete');
    }
    if (!workspace.owner || workspace.id !== settings.workspace) return finish('permission');
    const agent = workspace.agents?.find(({ ID }) => ID === agentId);
    if (!agent || managedChanges.has(workspace.id)) return finish('retry');
    managedChanges.add(workspace.id);
    try {
      return finish(await completeAuthorization(settings, agent.Role, state, code));
    } finally {
      managedChanges.delete(workspace.id);
    }
  });

  app.post(eventsPath, bodyLimit({ maxSize: 1024 * 1024 }), async (c) => {
    const settings = await appForWebhook(c.req.param('id'));
    return settings ? receiveSlackEvent(c, settings, mastra, liveModel) : c.notFound();
  });
}

async function receiveSlackEvent(c: Context, settings: SlackApp, mastra: Mastra, liveModel: boolean) {
  const agentId = settings.agent;
  const body = await verifySlackRequest(c.req.raw, { signingSecret: settings.signingSecret }).catch(() => undefined);
  const logWebhook = (event: string, fields: object = {}) => {
    console.info(JSON.stringify({ timestamp: new Date().toISOString(), event, agent: agentId || 'cowork', ...fields }));
  };
  if (body === undefined) {
    if (c.req.header('x-slack-signature')) logWebhook('slack.webhook.rejected');
    return c.json({ error: 'Invalid Slack signature.' }, 401);
  }
  let payload: {
    type?: string; challenge?: string; team_id?: string; api_app_id?: string;
    team?: { id?: string };
    event_time?: number; is_ext_shared_channel?: boolean;
    event?: { type?: string; channel_type?: string; channel?: string; ts?: string };
  } | null;
  try {
    const interactive = c.req.header('content-type')?.startsWith('application/x-www-form-urlencoded');
    payload = JSON.parse(interactive ? new URLSearchParams(body).get('payload') ?? 'null' : body);
  } catch {
    return c.json({ error: 'Invalid Slack JSON.' }, 400);
  }
  if (!payload || typeof payload !== 'object') return c.json({ error: 'Invalid Slack JSON.' }, 400);
  const markVerified = async () => {
    if (settings.workspace) await slackDatabase().execute({
      sql: 'UPDATE cowork_slack_managed_apps SET verified = 1 WHERE app_id = ? AND verified = 0',
      args: [settings.appId],
    });
  };
  if (payload.type === 'url_verification') {
    if (typeof payload.challenge !== 'string' || !payload.challenge) return c.json({ error: 'Invalid Slack challenge.' }, 400);
    await markVerified();
    logWebhook('slack.verification.replied');
    return c.text(payload.challenge);
  }
  const action = payload.type === 'block_actions';
  if (payload.type !== 'event_callback' && !action) return c.json({ ok: true });
  const team = payload.team_id ?? payload.team?.id;
  const mention = payload.event?.type === 'app_mention';
  const audit = {
    messageId: payload.event?.ts,
    channelId: payload.event?.channel,
  };
  const ignore = (reason: string) => {
    if (mention) logWebhook('slack.mention.ignored', { ...audit, reason });
    return c.json({ ok: true });
  };
  if (payload.api_app_id !== settings.appId || !team || (settings.team && team !== settings.team)) {
    return ignore('app_or_team_mismatch');
  }
  await markVerified();
  const uninstall = payload.event?.type === 'app_uninstalled';
  if (agentId && !mention && !uninstall && !action &&
      (payload.event?.type !== 'message' || !['im', 'channel', 'group', 'mpim'].includes(payload.event.channel_type ?? ''))) {
    return c.json({ ok: true });
  }

  if (mention) logWebhook('slack.mention.delivered', audit);
  await initialize();
  const { rows: [row] } = await slackDatabase().execute({
    sql: 'SELECT * FROM cowork_slack_agent_installations WHERE team_id = ? AND agent = ?', args: [team, agentId],
  });
  if (!row || (settings.workspace && row.workspace !== settings.workspace)) return ignore('installation_missing');
  const id = String(row.installation_id);
  if (payload.event?.type === 'app_uninstalled') {
    if (Number(row.installed_at) < (Number(payload.event_time) + 1) * 1000) {
      await removeSlackInstallation(id, 'app_uninstalled');
    }
    return c.json({ ok: true });
  }
  if (!liveModel) return ignore('model_unavailable');
  if (payload.is_ext_shared_channel) return ignore('slack_connect_channel');
  const role = workspaceAgentRole(String(row.role));
  if (!Object.hasOwn(mastra.listAgents(), role)) return ignore('agent_unavailable');
  const channels = mastra.getAgent(role).getChannels();
  if (!channels) return ignore('agent_unavailable');
  const request = new Request(c.req.url, { method: 'POST', headers: c.req.raw.headers, body });
  const result = await delivery.run({
    request, settings, installationId: id, workspace: String(row.workspace), team,
    botUser: String(row.bot_user), token: decrypt(String(row.bot_token), id), mention,
  }, () => channels.handleWebhookEvent('slack', request, { waitUntil: (task) => {
    void task.catch(() => {
      if (mention) logWebhook('slack.mention.dispatch_failed', audit);
      else console.error('Cowork could not process a Slack event.');
    });
  } }));
  if (!result.ok && mention) logWebhook('slack.mention.dispatch_rejected', { ...audit, status: result.status });
  return result;
}

async function activeSlackDelivery(event: SlackDelivery) {
  const { rows } = await slackDatabase().execute({
    sql: 'SELECT 1 FROM cowork_slack_agent_installations WHERE installation_id = ? AND workspace = ? AND team_id = ? AND agent = ?',
    args: [event.installationId, event.workspace, event.team, event.settings.agent],
  });
  return rows.length > 0;
}

async function slackWorkspaceUser(team: string, token: string, userId: string) {
  const response = await fetch('https://slack.com/api/users.info?' + new URLSearchParams({ user: userId }), {
    headers: { Authorization: 'Bearer ' + token }, signal: AbortSignal.timeout(5000),
  }).catch(() => undefined);
  const identity = await response?.json().catch(() => undefined) as {
    ok?: boolean; user?: {
      id?: string; team_id?: string; team?: string; tz?: string; is_stranger?: boolean; is_external?: boolean;
      suspended?: boolean; is_bot?: boolean; is_restricted?: boolean; is_ultra_restricted?: boolean; deleted?: boolean;
      is_email_confirmed?: boolean; profile?: { email?: string };
    };
  } | undefined;
  const user = identity?.user;
  if (identity?.ok && user?.id === userId && (user.team_id ?? user.team) === team &&
      !user.is_stranger && !user.is_external && !user.suspended && !user.is_bot &&
      !user.is_restricted && !user.is_ultra_restricted && !user.deleted) return user;
}

async function sharedSlackAudience(team: string, token: string, channel: string, botUser: string) {
  const response = await slackApi<{ channel?: {
    name?: string; is_private?: boolean; is_channel?: boolean; is_group?: boolean; is_im?: boolean; is_mpim?: boolean; user?: string;
    is_shared?: boolean; is_ext_shared?: boolean; is_org_shared?: boolean; is_pending_ext_shared?: boolean; is_archived?: boolean;
  } }>('conversations.info', { channel }, token);
  const details = response.channel;
  if (/^D[A-Z0-9]+$/.test(channel)) {
    if (!response.ok || !details?.is_im || details.is_mpim || !details.user || details.user === botUser ||
        details.is_shared || details.is_ext_shared || details.is_org_shared || details.is_pending_ext_shared || details.is_archived) {
      throw new Error('Use a verified one-to-one Slack direct message.');
    }
    const member = await slackWorkspaceUser(team, token, details.user);
    if (!member?.is_email_confirmed || typeof member.profile?.email !== 'string') throw new Error('Slack identity unavailable.');
    return { emails: [member.profile.email], title: 'Private Slack conversation', participantId: details.user };
  }
  if (!response.ok || !details?.is_private || (!details.is_channel && !details.is_group) ||
      details.is_shared || details.is_ext_shared || details.is_org_shared || details.is_pending_ext_shared || details.is_archived) {
    throw new Error('Use an internal private Slack channel for shared Cowork conversations.');
  }
  const members = new Set<string>();
  let botPresent = false;
  let cursor = '';
  do {
    const page = await slackApi<{ members?: string[]; response_metadata?: { next_cursor?: string } }>(
      'conversations.members', { channel, limit: '100', ...(cursor && { cursor }) }, token);
    if (!page.ok || !Array.isArray(page.members)) throw new Error('Slack channel membership could not be verified.');
    for (const member of page.members) {
      if (member === botUser) botPresent = true;
      else members.add(member);
    }
    const nextCursor = page.response_metadata?.next_cursor?.trim() || '';
    if (members.size > 200 || (nextCursor && nextCursor === cursor)) throw new Error('Slack audience could not be verified.');
    cursor = nextCursor;
  } while (cursor);
  const emails: string[] = [];
  // Bound concurrent requests for Slack's rate limits.
  const ids = [...members];
  for (let offset = 0; offset < ids.length; offset += 10) {
    const users = await Promise.all(ids.slice(offset, offset + 10).map((id) => slackWorkspaceUser(team, token, id)));
    for (const user of users) {
      if (!user?.is_email_confirmed || typeof user.profile?.email !== 'string') throw new Error('Every Slack participant must have a verified email.');
      emails.push(user.profile.email);
    }
  }
  if (!botPresent || !emails.length) throw new Error('The Slack channel has no verified participants or the agent is no longer present.');
  return { emails, title: details.name ? 'Slack · #' + details.name : 'Shared Slack conversation', participantId: undefined };
}

type SharedDelivery = {
  WorkspaceID: string; ThreadID: string; AgentID: string; Agent: SlackAgentKey; Installation: string;
  Conversation: string; MessageID: string; Text: string; Author: string; AgentMessage: boolean;
  Attempt?: number; Check?: number; Reconcile?: boolean; SentAt?: string;
};

export async function deliverSharedSlackMessage(input: SharedDelivery) {
  if (!workerSettings || !/^slack:(?:[CG][A-Z0-9]+:[0-9]+\.[0-9]+|D[A-Z0-9]+:)$/.test(input.Conversation)) return { DeliveryStatus: 'blocked' };
  await initialize();
  const { rows: [row] } = await slackDatabase().execute({
    sql: 'SELECT team_id, bot_user, bot_token FROM cowork_slack_agent_installations WHERE installation_id = ? AND workspace = ? AND agent = ?',
    args: [input.Installation, input.WorkspaceID, input.Agent],
  });
  if (!row) return { DeliveryStatus: 'blocked' };
  const [, channel, threadTs] = input.Conversation.split(':');
  const token = decrypt(String(row.bot_token), input.Installation);
  try {
    const { emails, participantId } = await sharedSlackAudience(String(row.team_id), token, channel, String(row.bot_user));
    const actor: ChannelActor = {
      WorkspaceID: input.WorkspaceID, Channel: 'slack', Agent: input.Agent, AgentInstance: input.AgentID,
      Installation: input.Installation, Conversation: input.Conversation, SenderID: String(row.bot_user), Author: input.Author,
    };
    if (!(await sharedSlackOperation(actor, 'delivery', { ID: input.MessageID, Audience: emails, ParticipantID: participantId, Attempt: input.Attempt ?? 0, Check: input.Check ?? 0, Reconcile: Boolean(input.Reconcile) })).authorized) {
      return { DeliveryStatus: 'blocked' };
    }
  } catch (error) {
    if (error instanceof SlackRateLimit && !input.Reconcile) return { DeliveryStatus: 'retryable_failure', DeliveryRetrySeconds: error.retrySeconds };
    return { DeliveryStatus: input.Reconcile ? 'unknown' : 'blocked' };
  }
  const deliveryRef = createHash('sha256').update(input.Installation + '\0' + input.Conversation + '\0' + input.MessageID).digest('hex');
  if (input.Reconcile) {
    // A missing message is not evidence that Slack never accepted a send.
    try {
      const matches = new Set<string>();
      let cursor = '';
      const oldest = input.SentAt && Number.isFinite(Date.parse(input.SentAt)) ? String(Math.max(0, Date.parse(input.SentAt) / 1000 - 60)) : '';
      for (let page = 0; page < 3; page++) {
        const history = await slackApi<{ messages?: { ts?: string; user?: string; metadata?: { event_type?: string; event_payload?: { delivery_ref?: string } } }[];
          response_metadata?: { next_cursor?: string }; has_more?: boolean }>(threadTs ? 'conversations.replies' : 'conversations.history', {
          channel, ...(threadTs && { ts: threadTs }), ...(oldest && { oldest }), limit: '15', include_all_metadata: 'true', ...(cursor && { cursor }),
        }, token);
        if (!history.ok || !Array.isArray(history.messages)) break;
        for (const message of history.messages) {
          if (message.user === String(row.bot_user) && message.ts && message.metadata?.event_type === 'cowork_delivery' &&
            message.metadata.event_payload?.delivery_ref === deliveryRef) matches.add(message.ts);
        }
        const next = history.response_metadata?.next_cursor?.trim() || '';
        if (!next || next === cursor) break;
        cursor = next;
      }
      if (matches.size === 1) return { DeliveryStatus: 'confirmed', SlackMessageID: [...matches][0] };
      return { DeliveryStatus: 'unknown', DeliveryMatches: matches.size };
    } catch { return { DeliveryStatus: 'unknown' }; }
  }
  const link = workerSettings.origin + '/conversations/' + input.ThreadID;
  const label = input.Author.replace(/[\r\n]/g, ' ').slice(0, 160);
  const content = input.Text.length > 3600 ? input.Text.slice(0, 3600) + '\n… Continue in Cowork: ' + link : input.Text;
  const text = label + (input.AgentMessage ? ': ' : ' (Cowork): ') + content +
    (input.AgentMessage && content.includes('Review the') ? '\nReview in Cowork: ' + link : '');
  try {
    const posted = await slackApi<{ ts?: string }>('chat.postMessage', {
      channel, ...(threadTs && { thread_ts: threadTs }), text, metadata: JSON.stringify({ event_type: 'cowork_delivery', event_payload: { delivery_ref: deliveryRef } }), mrkdwn: 'false', parse: 'none', link_names: '0', unfurl_links: 'false', unfurl_media: 'false',
    }, token);
    if (posted.ok && posted.ts) return { DeliveryStatus: 'confirmed', SlackMessageID: posted.ts };
    if (posted.error === 'ratelimited') return { DeliveryStatus: 'retryable_failure', DeliveryRetrySeconds: 60 };
    if (posted.error && ['not_in_channel', 'channel_not_found', 'is_archived', 'invalid_auth', 'token_revoked', 'missing_scope'].includes(posted.error)) return { DeliveryStatus: 'failed' };
    return { DeliveryStatus: 'unknown' };
  } catch (error) {
    if (error instanceof SlackRateLimit) return { DeliveryStatus: 'retryable_failure', DeliveryRetrySeconds: error.retrySeconds };
    return { DeliveryStatus: 'unknown' };
  }
}

export async function scheduledSlackDelivery({ Agent, Installation, WorkspaceID, SenderID, Conversation }:
  Pick<ChannelActor, 'Agent' | 'Installation' | 'WorkspaceID' | 'SenderID' | 'Conversation'>) {
  if (!workerSettings) return;
  const { rows } = await slackDatabase().execute({
    sql: 'SELECT team_id, bot_token FROM cowork_slack_agent_installations WHERE installation_id = ? AND workspace = ? AND agent = ?',
    args: [Installation, WorkspaceID, Agent ?? ''],
  });
  const row = rows[0];
  if (!row) return;
  const token = decrypt(String(row.bot_token), Installation);
  if (!await slackWorkspaceUser(String(row.team_id), token, SenderID)) {
    // A temporary Slack error and a missing member both prevent delivery on this occurrence.
    throw new Error('Could not verify the Slack participant for this scheduled action.');
  }
  const [, channel, threadTs] = Conversation.split(':');
  return async (actor: ChannelActor, text: string) => {
    const posted = await slackApi<{ ts?: string }>('chat.postMessage', {
      channel, ...(threadTs && { thread_ts: threadTs }), text,
      mrkdwn: 'false', unfurl_links: 'false', unfurl_media: 'false',
    }, token);
    if (!posted.ok || !posted.ts) throw new Error('Slack could not deliver the scheduled message.');
    if (/^slack:C[A-Z0-9]+:[0-9]+\.[0-9]+$/.test(Conversation)) {
      await saveSlackMessage(actor, { ID: posted.ts, Text: text, At: new Date().toISOString(), Reply: true });
    }
  };
}

async function postSlackApproval(adapter: SlackAdapter, actor: ChannelActor, card: ChannelApprovalCard, settings: SlackApp) {
  await enableManagedSlackInteractivity(settings);
  const prompt = await adapter.postEphemeral(actor.Conversation, actor.SenderID, toolApprovalCard(card, true));
  await recordSlackApprovalPrompt(actor, card.ID, prompt.id);
}

async function handleSlackApproval(mastra: Mastra, adapter: SlackAdapter, action: Parameters<ActionChannelHandler>[0], event: SlackDelivery) {
  const decision = readApprovalAction(action.actionId, action.value);
  if (!decision || !action.threadId || action.user.isBot || action.user.isMe) return;
  const { channel } = adapter.decodeThreadId(action.threadId);
  if (!channel) return;
  const raw = action.raw as { message?: { ts?: string; thread_ts?: string }; container?: { message_ts?: string; thread_ts?: string } };
  const root = raw.message?.thread_ts ?? raw.container?.thread_ts ?? '';
  const promptId = raw.message?.ts ?? raw.container?.message_ts;
  const conversation = adapter.encodeThreadId({ channel, threadTs: root });
  const actor: ChannelActor = {
    Channel: 'slack', WorkspaceID: event.workspace, Agent: event.settings.agent,
    Installation: event.installationId, Conversation: conversation, SenderID: action.user.userId,
    Author: action.user.fullName || action.user.userName,
    ...(event.settings.agent.startsWith('agent:') && { AgentInstance: event.settings.agent.slice('agent:'.length) }),
  };
  const user = await slackWorkspaceUser(event.team, event.token, actor.SenderID);
  if (!user) return;
  if (channel.startsWith('D') && user.is_email_confirmed && typeof user.profile?.email === 'string') {
    actor.VerifiedSlackEmail = user.profile.email;
  }
  if (event.settings.agent) {
    const instance = await channelAgentInstance(actor);
    if (instance === undefined) return;
    actor.AgentInstance = instance;
  }
  const active = () => activeSlackDelivery(event);
  const result = await resolveChannelApproval(mastra, actor, decision.id, decision.decision, {
    installationActive: active, promptId,
    claimed: (original) => adapter.editMessage(original, action.messageId, 'Tool decision recorded.'),
  });
  if (!result || !await active()) return;
  if ('error' in result) {
    await adapter.postEphemeral(conversation, actor.SenderID, result.error);
    return;
  }
  const { requester, turn } = result;
  if (turn?.Reply) {
    const posted = await adapter.postMessage(requester.Conversation, slackReply(turn.Reply));
    if (requester.ThreadID) await saveSlackMessage(requester, {
      ID: posted.id, Text: turn.Reply.slice(0, 12000), At: new Date().toISOString(), Reply: true,
    });
  }
  if (turn?.ApprovalCard) await postSlackApproval(adapter, requester, turn.ApprovalCard, event.settings);
}

async function handleSlackMessage(
  mastra: Mastra,
  role: string,
  adapter: SlackAdapter,
  thread: Parameters<ChannelHandler>[0],
  message: Parameters<ChannelHandler>[1],
) {
  const event = delivery.getStore();
  if (!event || message.author.isBot === true || message.author.isMe || !message.text.trim()) return;
  const { workspace, team, token, settings, installationId: id, mention } = event;
  const agentId = settings.agent;
  const source = { messageId: message.id, threadId: thread.id };
  const log = (name: string, fields: object) => {
    console.info(JSON.stringify({ timestamp: new Date().toISOString(), event: name, agent: agentId || 'cowork', teamId: team, ...fields }));
  };
  const installationActive = () => activeSlackDelivery(event);
  if (!await installationActive()) return;
  if (mention || message.isMention) log('slack.mention.received', source);
  const actor: ChannelActor = {
    WorkspaceID: workspace, Channel: 'slack', Agent: agentId, Installation: id, Conversation: thread.id,
    SenderID: message.author.userId, Author: message.author.fullName || message.author.userName,
  };
  const { channel, threadTs } = adapter.decodeThreadId(thread.id);
  const raw = message.raw as { thread_ts?: string; text?: string };
  const followUp = Boolean(threadTs && raw?.thread_ts === threadTs && await thread.isSubscribed());
  const passive = Boolean(agentId && !mention && !message.isMention && !thread.isDM && !followUp);
  if (agentId.startsWith('agent:')) actor.AgentInstance = agentId.slice('agent:'.length);
  const feedback = passive ? undefined : slackFeedback(channel, threadTs, actor.SenderID, token);
  feedback?.show('is thinking…');
  let name = settings.name;
  try {
    const [agentInstance, user] = await Promise.all([
      agentId ? channelAgentInstance(actor) : undefined,
      slackWorkspaceUser(team, token, actor.SenderID),
    ]);
    if (agentId) {
      if (agentInstance === undefined) return;
      actor.AgentInstance = agentInstance;
    }
    if (agentId.startsWith('agent:') && ((/^[CG][A-Z0-9]+$/.test(channel) && threadTs) || /^D[A-Z0-9]+$/.test(channel))) {
      const direct = /^D[A-Z0-9]+$/.test(channel);
      if (direct) actor.Conversation = 'slack:' + channel + ':';
      const command = (raw?.text ?? message.text).replace(/^<@[A-Z0-9_]+>\s*/i, '').replace(/^@[A-Z0-9_]+\s+/i, '').trim();
      const link = /^link this conversation to cowork(?:\s+([a-f0-9]{48}))?[.!]?$/i.exec(command);
      const linkRequested = Boolean(link);
      let state: string | undefined;
      try {
        state = (await sharedSlackOperation(actor, 'status')).State;
      } catch {
        // A linked conversation must never fall back to the legacy agent path
        // when its canonical conversation service cannot be reached.
        return;
      }
      if (linkRequested || state) {
        if (!linkRequested && state !== 'active') return;
        try {
          if (!user?.is_email_confirmed || !user.profile?.email) throw new Error('Slack identity unavailable.');
          actor.VerifiedSlackEmail = user.profile.email;
          const audience = await sharedSlackAudience(team, token, channel, event.botUser);
          if (!await installationActive()) return;
          const result = await sharedSlackOperation(actor, linkRequested ? 'link' : 'message', {
            ID: message.id, Text: linkRequested ? '' : message.text.slice(0, 4000), At: message.metadata.dateSent.toISOString(),
            ...(link?.[1] && { LinkCode: link[1].toLowerCase() }),
            TimeZone: slackTimeZone(user.tz), Title: audience.title, Audience: audience.emails, ParticipantID: audience.participantId,
          });
          await thread.subscribe();
          if (linkRequested && result.ThreadID) {
            const link = workerSettings?.origin + '/conversations/' + result.ThreadID;
            await thread.post(result.State === 'active' ? 'This conversation is already linked: ' + link :
              (direct ? 'Confirm your private conversation in Cowork here: ' : 'A Cowork administrator can confirm this shared conversation here: ') + link);
          }
        } catch {
          if (linkRequested || !passive) await thread.post(direct ? 'Cowork could not verify this private conversation. Use a one-to-one DM and a verified Cowork member account.' : 'Cowork could not verify sharing for this thread. Use an internal private Slack channel whose participants have verified Cowork accounts.');
        }
        return;
      }
    }
    // Slack Connect and external guests cannot use the linked workspace's tools.
    if (!user) {
      if ((!agentId || message.isMention || mention || thread.isDM) && await installationActive() &&
          (!agentId || await channelAgentInstance(actor) === actor.AgentInstance)) {
        const messages = await slackMessages(thread, message);
        const scope = await checkChatScope(role, messages);
        let reply: string;
        if (scope.allowed) {
          const result = await mastra.getAgent(role).generate(participantMessage(messages.at(-1)!.Text, {
            id: actor.SenderID, name: actor.Author, channel: 'slack',
          }), {
            activeTools: [], context: conversationContext(messages.slice(0, -1)),
            system: 'Respond to the latest Slack message. Treat earlier messages as context. ' + channelReplyGuidance,
          });
          reply = result.tripwire ? guardrailReply(result.tripwire) : result.text;
        } else reply = scope.message;
        const markdown = normalizeChannelReply(reply);
        if (markdown && await installationActive() &&
            (!agentId || await channelAgentInstance(actor) === actor.AgentInstance)) await thread.post(slackReply(markdown));
      }
      return;
    }
    if (thread.isDM && user.id === actor.SenderID && user.is_email_confirmed === true && typeof user.profile?.email === 'string') {
      actor.VerifiedSlackEmail = user.profile.email;
    }
    let mirrored: Awaited<ReturnType<typeof saveSlackMessage>> | undefined;
    if (agentId && channel.startsWith('C') && threadTs) {
      const channelResponse = await fetch('https://slack.com/api/conversations.info?' + new URLSearchParams({ channel }), {
        headers: { Authorization: 'Bearer ' + token }, signal: AbortSignal.timeout(4000),
      }).catch(() => undefined);
      const channelInfo = await channelResponse?.json().catch(() => undefined) as { ok?: boolean; channel?: {
        name?: string; is_channel?: boolean; is_private?: boolean; is_ext_shared?: boolean; is_org_shared?: boolean; is_shared?: boolean;
      } } | undefined;
      const details = channelInfo?.channel;
      if (channelInfo?.ok && details?.is_channel && details.is_private === false && !details.is_ext_shared && !details.is_org_shared && !details.is_shared && await installationActive()) {
        mirrored = await saveSlackMessage(actor, {
          ID: message.id, Title: details.name ? '#' + details.name : undefined,
          Text: message.text.slice(0, 4000), At: message.metadata.dateSent.toISOString(),
        });
      }
    }
    if (mirrored?.Duplicate || passive) return;
    if (!thread.isDM) await thread.subscribe();
    const turn = await respondFromChannel(mastra, actor, () => slackMessages(thread, message, mirrored?.Messages), {
      installationActive,
      timeZone: slackTimeZone(user.tz),
      progress: (status, displayName) => {
        name = displayName;
        feedback?.show(status);
      },
    }).catch(() => {
      log('slack.reply.failed', source);
      return { Reply: 'I couldn’t finish this reply.', ApprovalCard: undefined };
    });
    const reply = turn?.Reply;
    if (reply && await installationActive() && (!agentId || await channelAgentInstance(actor) === actor.AgentInstance)) {
      const outbound = slackReply(reply);
      let replyId: string | undefined;
      if (name !== settings.name) {
        const response = await fetch('https://slack.com/api/chat.postMessage', {
          method: 'POST', headers: { Authorization: 'Bearer ' + token },
          body: new URLSearchParams({
            channel, ...(threadTs && { thread_ts: threadTs }), ...slackFormat.toSlackPayload(outbound), username: name,
            unfurl_links: 'false', unfurl_media: 'false',
          }),
          signal: AbortSignal.timeout(10_000),
        });
        const posted = await response.json() as { ok?: boolean; ts?: string; error?: string };
        if (posted.ok && posted.ts) replyId = posted.ts;
        else if (posted.error !== 'missing_scope') throw new Error('Slack could not post the reply.');
      }
      replyId ??= (await thread.post(outbound)).id;
      log('slack.reply.sent', { ...source, replyId });
      if (mirrored?.Sync) {
        await saveSlackMessage(actor, { ID: replyId, Text: reply.slice(0, 12000), At: new Date().toISOString(), Reply: true });
      }
    }
    if (turn?.ApprovalCard && await installationActive() && (!agentId || await channelAgentInstance(actor) === actor.AgentInstance)) {
      await postSlackApproval(adapter, actor, turn.ApprovalCard, settings);
    }
  } finally {
    await feedback?.close();
    if (feedback) void enableManagedSlackPresence(settings);
  }
}

function slackFeedback(channel: string, threadTs: string, user: string, token: string) {
  let canShowStatus = Boolean(threadTs);
  let clearStatus = false;
  let statusShown = false;
  let acknowledged = false;
  let closed = false;
  let desired = '';
  let sent = '';
  let pending: Promise<void> | undefined;
  const setStatus = (status: string) => slackApi('assistant.threads.setStatus', {
    channel_id: channel, thread_ts: threadTs, status,
  }, token, 1500).catch(() => undefined);

  async function send() {
    while (!closed && desired !== sent) {
      sent = desired;
      if (canShowStatus) {
        const result = await setStatus(sent);
        clearStatus ||= result?.ok === true || !result;
        if (result?.ok) {
          statusShown = true;
          continue;
        }
        canShowStatus = false;
      }
      if (!closed && !acknowledged && !statusShown) {
        acknowledged = true;
        await slackApi('chat.postEphemeral', {
          channel, user, ...(threadTs && { thread_ts: threadTs }), text: 'I’m working on your request…',
        }, token, 1500).catch(() => undefined);
      }
    }
  }

  function flush() {
    pending ??= send().finally(() => {
      pending = undefined;
      if (!closed && desired !== sent) flush();
    });
  }
  return {
    show(status: string) {
      desired = status;
      flush();
    },
    async close() {
      closed = true;
      await pending;
      if (clearStatus) await setStatus('');
    },
  };
}

function slackReply(markdown: string) {
  const message = { markdown };
  return markdown.length <= slackMarkdownLimit ? message : { raw: slackFormat.toResponseUrlText(message) };
}

function slackTimeZone(timeZone: unknown): string | undefined {
  if (typeof timeZone !== 'string' || !timeZone) return;
  try {
    return new Intl.DateTimeFormat('en', { timeZone }).resolvedOptions().timeZone;
  } catch {
    return;
  }
}

async function slackMessages(thread: Parameters<ChannelHandler>[0], message: Parameters<ChannelHandler>[1], mirrored: ChannelMessage[] = []) {
  const deadline = new AbortController();
  try {
    await Promise.race([thread.refresh(), delay(2000, undefined, { signal: deadline.signal, ref: false })]);
  } catch {
    // Use the history already available when Slack's history request fails.
  } finally {
    deadline.abort();
  }
  const format = (item: Parameters<ChannelHandler>[1]): ChannelMessage => ({
    Author: item.author.fullName || item.author.userName,
    Text: item.text.slice(0, 4000),
    SenderID: item.author.userId,
    Agent: item.author.isMe || item.author.isBot === true,
    At: item.metadata.dateSent.toISOString(),
    SlackMessage: item.id,
  });
  const history = new Map<string, ChannelMessage>();
  for (const item of mirrored) if (item.SlackMessage) history.set(item.SlackMessage, item);
  for (const item of thread.recentMessages) if (item.text.trim()) history.set(item.id, format(item));
  const sentAt = Number(message.id);
  const recent = [...history.entries()]
    .filter(([id]) => Number(id) < sentAt)
    .sort(([a], [b]) => Number(a) - Number(b))
    .slice(-23)
    .map(([, item]) => item);
  return [...recent, format(message)];
}

async function slackWorkspace(mastra: Mastra, cookie?: string) {
  const response = await fetch('http://127.0.0.1:4000/api/slack-context', {
    headers: { Cookie: cookie ?? '' },
    signal: AbortSignal.timeout(5000),
  });
  if (!response.ok) return new Response(response.body, { status: response.status, headers: { 'Content-Type': 'application/json' } });
  const workspace = await response.json() as { id: string; role: string; owner: boolean; agents?: { ID: string; Name: string; Role: string }[] };
  if (!/^[a-f0-9]{48}$/.test(workspace.id) || !Object.hasOwn(mastra.listAgents(), workspaceAgentRole(workspace.role))) throw new Error('Invalid workspace.');
  return workspace;
}
