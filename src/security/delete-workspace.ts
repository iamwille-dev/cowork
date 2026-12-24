import { Client } from 'pg';
import { createDecipheriv } from 'node:crypto';
import { createClient } from '@libsql/client';
import { LibSQLStore } from '@mastra/libsql';
import { Memory } from '@mastra/memory';
import { access, mkdir, rm, writeFile } from 'node:fs/promises';
import { resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

function identifier(value: string) {
  if (!/^[a-zA-Z_][a-zA-Z0-9_]*$/.test(value)) throw new Error('Invalid database schema');
  return `"${value}"`;
}
async function exists(path: string) { try { await access(path); return true; } catch { return false; } }

type Options = {
  workspace: string; databaseUrl: string; schema?: string; connectionSchema?: string;
  stateDir: string; execute?: boolean; confirmation?: string; maintenance?: boolean; encryptionKey?: string;
  revokeGoogle: (token: string) => Promise<void>;
  revokeComposio?: (workspace: string, account: string) => Promise<void>;
};

async function revokeGoogleToken(token: string) {
  const response = await fetch('https://oauth2.googleapis.com/revoke', {
    method: 'POST', body: new URLSearchParams({ token }), signal: AbortSignal.timeout(10_000),
  });
  // Google's invalid_token response means the credential is already unusable.
  const alreadyRevoked = response.status === 400 && (await response.json().catch(() => ({})) as { error?: string }).error === 'invalid_token';
  await response.body?.cancel().catch(() => {});
  if (!response.ok && !alreadyRevoked) throw new Error('Google revocation failed; retry before erasing credentials');
}

async function revokeComposioAccount(workspace: string, account: string) {
  if (!/^[A-Za-z0-9_-]{1,120}$/.test(account) || !process.env.COMPOSIO_API_KEY) {
    throw new Error('Composio credential cleanup requires a valid account reference and project key');
  }
  const endpoint = 'https://backend.composio.dev/api/v3.1/connected_accounts/' + account;
  const headers = { 'x-api-key': process.env.COMPOSIO_API_KEY };
  const response = await fetch(endpoint, { headers, signal: AbortSignal.timeout(15_000), redirect: 'error' });
  if (response.status === 404) return;
  if (!response.ok) throw new Error('Composio account verification failed before erasure');
  const details = await response.json() as { id?: string; user_id?: string };
  if (details.id !== account || details.user_id !== 'cowork_workspace_' + workspace) {
    throw new Error('Composio account does not belong to the workspace being erased');
  }
  const revoked = await fetch(endpoint + '/revoke', { method: 'POST', headers, signal: AbortSignal.timeout(15_000), redirect: 'error' }).catch(() => undefined);
  await revoked?.body?.cancel().catch(() => {});
  const deleted = await fetch(endpoint, { method: 'DELETE', headers, signal: AbortSignal.timeout(15_000), redirect: 'error' });
  if (!deleted.ok && deleted.status !== 404) throw new Error('Composio credential cleanup failed; retry before erasure');
  await deleted.body?.cancel().catch(() => {});
}

/** Operator-only erasure. All app replicas, workers and sandboxes must be stopped first.
 * No HTTP route exposes this function. Dry-run is the default. See docs/security/data-deletion.md.
 */
export async function eraseWorkspace(options: Options) {
  const { workspace, stateDir, execute = false } = options;
  if (!/^[a-f0-9]{48}$/.test(workspace)) throw new Error('Invalid workspace ID');
  if (execute && (!options.maintenance || options.confirmation !== workspace)) {
    throw new Error('Execution requires maintenance mode and exact workspace confirmation');
  }
  const schema = identifier(options.schema || 'public');
  const connections = identifier(options.connectionSchema || 'agent_connections');
  const db = new Client({ connectionString: options.databaseUrl, application_name: 'cowork-erasure' });
  await db.connect();
  const memoryFile = resolve(stateDir, 'memory.db');
  const slackFile = resolve(stateDir, 'slack-oauth.db');
  const tombstoneFile = resolve(stateDir, 'deletion-tombstones', workspace + '.json');
  const sqlite = await exists(memoryFile) ? createClient({ url: `file:${memoryFile}` }) : undefined;
  const slack = await exists(slackFile) ? createClient({ url: `file:${slackFile}` }) : undefined;
  let store: LibSQLStore | undefined;
  try {
    await db.query('BEGIN');
    if (execute) await db.query(`SELECT revision FROM ${schema}.cowork_storage_revision WHERE singleton FOR UPDATE`);
    const records = `${schema}.cowork_records`;
    const result = await db.query(`SELECT payload FROM ${records} WHERE kind='Workspaces' AND record_key=$1`, [workspace]);
    const space = result.rows[0]?.payload as {
      Tasks?: { ID: string }[];
      SocialConnections?: { RemoteConnectionID?: string }[];
      SocialConnectionIntents?: Record<string, { RemoteConnectionID?: string }>;
    } | undefined;
    const accounts = await db.query(`SELECT payload->>'ClerkID' AS clerk_id, payload->>'Email' AS email FROM ${records} WHERE kind='Accounts' AND payload->>'Workspace'=$1`, [workspace]);
    const owners: string[] = accounts.rows.map(r => r.clerk_id).filter(Boolean);
    const emails: string[] = accounts.rows.map(r => r.email).filter(Boolean);
    const tasks = space?.Tasks?.map(t => t.ID) ?? [];
    const socialAccounts = new Set([
      ...(space?.SocialConnections ?? []),
      ...Object.values(space?.SocialConnectionIntents ?? {}),
    ].map(({ RemoteConnectionID }) => RemoteConnectionID).filter((id): id is string => Boolean(id)));
    if (tasks.some(id => !/^[a-f0-9]{48}$/.test(id))) throw new Error('Unexpected task identifier; manual review required');
    // Refuse a legacy import source that could resurrect erased data on a fresh database.
    if (await exists(resolve(stateDir, 'state.json'))) throw new Error('Legacy state.json requires migration/removal before erasure');
    let threads: { id: string; resourceId: string }[] = [];
    const workflowTables = new Map<string, string>();
    const scheduledRunPrefix = 'sched_schedule_cowork-';
    const workspaceSchedulePrefix = `schedule_cowork-${workspace}-`;
    const scheduleTables = new Map<string, string>();
    if (sqlite) {
      for (const [name, column] of [
        ['mastra_workflow_snapshot', 'run_id'],
        ['mastra_workflow_run_entries', 'run_id'],
        ['mastra_workflow_runs', 'run_id'],
        ['mastra_workflow_run_owners', 'runId'],
      ]) {
        if (!(await sqlite.execute({ sql: "SELECT name FROM sqlite_master WHERE type='table' AND name=?", args: [name] })).rows.length) continue;
        const table = identifier(name);
        const key = identifier(column);
        const unattributed = await sqlite.execute(`SELECT 1 FROM ${table} WHERE ${key} IS NULL
          OR NOT (
            (${key} LIKE 'cowork:%:%' AND length(${key}) = 92 AND substr(${key}, 56, 1) = ':'
              AND substr(${key}, 8, 48) NOT GLOB '*[^0-9a-f]*')
            OR (substr(${key}, 1, 22) = '${scheduledRunPrefix}' AND substr(${key}, 71, 1) = '-'
              AND substr(${key}, 23, 48) NOT GLOB '*[^0-9a-f]*')
          ) LIMIT 1`);
        if (unattributed.rows.length) throw new Error('Unattributed workflow runs require an ownership-reviewed erasure plan');
        workflowTables.set(table, key);
      }
      for (const [name, column] of [['mastra_schedule_triggers', 'schedule_id'], ['mastra_schedules', 'id']]) {
        const result = await sqlite.execute({ sql: "SELECT name FROM sqlite_master WHERE type='table' AND name=?", args: [name] });
        if (result.rows.length) scheduleTables.set(identifier(name), identifier(column));
      }
      // These stores are unused by the current runtime. If that changes, require an
      // ownership-aware cleanup implementation rather than silently leaving content behind.
      for (const name of ['mastra_ai_spans', 'mastra_observational_memory', 'mastra_background_tasks', 'mastra_harness_sessions']) {
        if ((await sqlite.execute({sql:"SELECT name FROM sqlite_master WHERE type='table' AND name=?",args:[name]})).rows.length &&
            Number((await sqlite.execute(`SELECT count(*) AS n FROM "${name}"`)).rows[0].n)) {
          throw new Error('Additional content stores require an ownership-reviewed erasure plan');
        }
      }
      const table = await sqlite.execute("SELECT name FROM sqlite_master WHERE name='mastra_threads'");
      if (table.rows.length) {
        const unscoped = await sqlite.execute("SELECT count(*) AS n FROM mastra_threads WHERE id LIKE 'cowork:slack:%' OR id LIKE 'cowork:telegram:%'");
        if (Number(unscoped.rows[0].n)) throw new Error('Unattributed legacy channel memory requires ownership migration before erasure');
        const rows = await sqlite.execute({ sql: 'SELECT id, "resourceId" FROM mastra_threads WHERE "resourceId"=? OR id LIKE ?', args: [workspace, `cowork:${workspace}:%`] });
        threads = rows.rows.map(r => ({ id: String(r.id), resourceId: String(r.resourceId) }));
      }
    }
    const hasConnections = (await db.query('SELECT to_regclass($1) AS name', [`${connections}.connections`])).rows[0].name;
    const credentialCount = hasConnections ? Number((await db.query(`SELECT count(*) FROM ${connections}.connections WHERE owner_id=ANY($1::text[])`, [owners])).rows[0].count) : 0;
    const report = { workspace, exists: Boolean(space), accounts: accounts.rowCount, memoryThreads: threads.length,
      taskArtifacts: tasks.length, credentials: credentialCount, socialCredentials: socialAccounts.size, executed: false };
    if (!execute) { await db.query('ROLLBACK'); return report; }
    if (hasConnections) {
      const gmail = await db.query(`SELECT id,owner_id,credential FROM ${connections}.connections WHERE owner_id=ANY($1::text[]) AND kind='gmail'`, [owners]);
      for (const row of gmail.rows) {
        const key = Buffer.from(options.encryptionKey || '', 'base64');
        const sealed = row.credential as Buffer;
        if (key.length !== 32 || sealed.length < 28) throw new Error('Credential revocation requires the encryption key');
        const decipher = createDecipheriv('aes-256-gcm', key, sealed.subarray(0,12));
        decipher.setAAD(Buffer.from(row.owner_id + '\0' + row.id));
        decipher.setAuthTag(sealed.subarray(-16));
        const token = Buffer.concat([decipher.update(sealed.subarray(12,-16)),decipher.final()]).toString();
        await options.revokeGoogle(token);
      }
    }
    for (const account of socialAccounts) await (options.revokeComposio ?? revokeComposioAccount)(workspace, account);
    // This tombstone contains no email, credential or content. Keep it outside restored backup sets.
    await mkdir(resolve(stateDir, 'deletion-tombstones'), { recursive: true, mode: 0o700 });
    await writeFile(tombstoneFile, JSON.stringify({ workspace, requestedAt: new Date().toISOString(), status: 'pending' }), { mode: 0o600 });
    if (sqlite) {
      await sqlite.execute('PRAGMA secure_delete=ON');
      for (const [table, key] of workflowTables) {
        await sqlite.execute({
          sql: `DELETE FROM ${table} WHERE ${key} LIKE ? OR ${key} GLOB ?`,
          args: [`cowork:${workspace}:%`, `sched_${workspaceSchedulePrefix}*`],
        });
      }
      for (const [table, key] of scheduleTables) {
        await sqlite.execute({ sql: `DELETE FROM ${table} WHERE ${key} GLOB ?`, args: [`${workspaceSchedulePrefix}*`] });
      }
      store = new LibSQLStore({ id: 'cowork-erasure', url: `file:${memoryFile}` });
      const memory = new Memory({ storage: store });
      for (const thread of threads) await memory.deleteThread(thread.id);
      await memory.settled();
      // Working memory is thread-scoped; remove empty resource records too.
      for (const resource of new Set([workspace, ...threads.map(t => t.resourceId)])) {
        await sqlite.execute({ sql: 'DELETE FROM mastra_resources WHERE id=? AND NOT EXISTS (SELECT 1 FROM mastra_threads WHERE "resourceId"=?)', args: [resource, resource] });
      }
      await store.close(); store = undefined;
      await sqlite.execute('PRAGMA wal_checkpoint(TRUNCATE)');
      await sqlite.execute('VACUUM');
    }
    if (slack) {
      await slack.execute('PRAGMA secure_delete=ON');
      const tables = (await slack.execute("SELECT name FROM sqlite_master WHERE type='table' AND name LIKE 'cowork_slack_%'")).rows;
      for (const row of tables) {
        const table = String(row.name);
        if (!/^cowork_slack_[a-z_]+$/.test(table)) throw new Error('Unexpected Slack table');
        const cols = (await slack.execute(`PRAGMA table_info("${table}")`)).rows;
        if (cols.some(c => c.name === 'workspace')) await slack.execute({ sql: `DELETE FROM "${table}" WHERE workspace=?`, args: [workspace] });
      }
      await slack.execute('PRAGMA wal_checkpoint(TRUNCATE)'); await slack.execute('VACUUM');
    }
    for (const id of tasks) await rm(resolve(stateDir, 'artifacts', id), { recursive: true, force: true });
    if (hasConnections) {
      for (const table of ['google_intents', 'github_intents', 'social_intents', 'cowork_social_migrations', 'activity_logs', 'workspace_credentials', 'connections']) {
        if ((await db.query('SELECT to_regclass($1) AS name', [`${connections}.${table}`])).rows[0].name) {
          await db.query(`DELETE FROM ${connections}.${identifier(table)} WHERE owner_id=ANY($1::text[])`, [owners]);
        }
      }
    }
    for (const table of ['cowork_drive_access', 'cowork_drive_items', 'cowork_social_metric_observations', 'cowork_tracking_outbox']) {
      if ((await db.query('SELECT to_regclass($1) AS name', [`${schema}.${table}`])).rows[0].name) {
        if (table === 'cowork_drive_items') await db.query(`UPDATE ${schema}.${table} SET parent_id=NULL WHERE workspace_id=$1`, [workspace]);
        await db.query(`DELETE FROM ${schema}.${table} WHERE workspace_id=$1`, [workspace]);
      }
    }
    await db.query(`DELETE FROM ${records} WHERE
      (kind='Accounts' AND payload->>'Workspace'=$1) OR
      (kind='Sessions' AND payload #>> '{}' = ANY($2::text[])) OR
      (kind='GuestGrants' AND payload->>'WorkspaceID'=$1) OR
      (kind IN ('Workspaces','AgentConnectionKeys','AgentConnectionThreads','GitTokens') AND record_key=$1) OR
      (kind='TelegramBots' AND (record_key=$1 OR record_key LIKE $1 || ':%'))`, [workspace, emails]);
    await db.query(`UPDATE ${schema}.cowork_storage_revision SET revision=revision+1 WHERE singleton`);
    await db.query('COMMIT');
    await writeFile(tombstoneFile, JSON.stringify({ workspace, completedAt: new Date().toISOString(), status: 'active-stores-erased', externalRevocationAndBackups: 'operator-verification-required' }), { mode: 0o600 });
    return { ...report, executed: true };
  } catch (error) {
    await db.query('ROLLBACK').catch(() => {});
    throw error;
  } finally {
    await store?.close(); sqlite?.close(); slack?.close(); await db.end();
  }
}

if (process.argv[1] && fileURLToPath(import.meta.url) === resolve(process.argv[1])) {
  const [workspace, confirmation] = process.argv.slice(2);
  // A separate connection DB needs a separately coordinated transaction; fail closed rather than omit it.
  if (process.env.AGENT_CONNECTIONS_DATABASE_URL) throw new Error('Separate Agent Connections database needs an operator-reviewed erasure plan');
  try {
    const result = await eraseWorkspace({ workspace, confirmation, execute: Boolean(confirmation),
      revokeGoogle: revokeGoogleToken,
      maintenance: process.env.COWORK_MAINTENANCE === '1', databaseUrl: process.env.DATABASE_URL || '',
      schema: process.env.COWORK_DATABASE_SCHEMA, encryptionKey: process.env.LOCAL_ENCRYPTION_KEY, stateDir: resolve(process.env.COWORK_STATE_DIR || 'backend/.cowork') });
    console.log(JSON.stringify(result));
  } catch (error) {
    // Driver errors can include connection details. Never print them.
    console.error(error instanceof Error && !('code' in error) ? error.message : 'Erasure failed; inspect securely and retry in maintenance mode.');
    process.exitCode = 1;
  }
}
