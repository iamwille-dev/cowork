import assert from 'node:assert/strict';
import { test } from 'node:test';
import { Client } from 'pg';
import { createClient } from '@libsql/client';
import { LibSQLStore } from '@mastra/libsql';
import { Memory } from '@mastra/memory';
import { mkdtemp, mkdir, writeFile, readFile, rm, readdir } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { resolve } from 'node:path';
import { createCipheriv, randomBytes, randomUUID } from 'node:crypto';
import { eraseWorkspace } from './delete-workspace.ts';

test('operator erasure removes synthetic workspace data, revokes Gmail, and preserves another tenant', async t => {
  const url = process.env.TEST_DATABASE_URL;
  if (!url) return t.skip('TEST_DATABASE_URL required');
  const schema = 'erasure_' + randomBytes(6).toString('hex');
  const cs = schema + '_connections';
  const stateDir = await mkdtemp(resolve(tmpdir(), 'cowork-erasure-'));
  const db = new Client({ connectionString:url }); await db.connect();
  t.after(async () => { await db.query(`DROP SCHEMA "${schema}" CASCADE; DROP SCHEMA "${cs}" CASCADE`); await db.end(); await rm(stateDir,{recursive:true,force:true}); });
  await db.query(`CREATE SCHEMA "${schema}"; CREATE SCHEMA "${cs}"; SET search_path TO "${schema}";
    CREATE TABLE cowork_records(kind text, record_key text, payload jsonb, PRIMARY KEY(kind,record_key));
    CREATE TABLE cowork_storage_revision(singleton boolean PRIMARY KEY, revision bigint); INSERT INTO cowork_storage_revision VALUES(true,0);
    CREATE TABLE cowork_drive_items(workspace_id text,id text,parent_id text,content text); CREATE TABLE cowork_drive_access(workspace_id text, detail text)`);
  await db.query(`SET search_path TO "${cs}"`);
  for (const file of (await readdir('backend/connections/schema')).sort()) await db.query(await readFile('backend/connections/schema/'+file,'utf8'));
  const a='a'.repeat(48), b='b'.repeat(48), task='c'.repeat(48), marker='CASA-SYNTHETIC-DELETE-ME';
  const key=randomBytes(32), nonce=randomBytes(12), cipher=createCipheriv('aes-256-gcm',key,nonce);
  cipher.setAAD(Buffer.from('user_a\0connection_a'));
  const credential=Buffer.concat([nonce,cipher.update('synthetic-refresh'),cipher.final(),cipher.getAuthTag()]);
  for(const [kind,id,payload] of [
    ['Workspaces',a,{ID:a,Messages:[marker],Tasks:[{ID:task,Result:marker}]}],['Workspaces',b,{ID:b,Messages:['KEEP']}],
    ['Accounts','a@test.invalid',{Email:'a@test.invalid',ClerkID:'user_a',Workspace:a}],['Accounts','b@test.invalid',{Email:'b@test.invalid',ClerkID:'user_b',Workspace:b}],
    ['Sessions','session-a','a@test.invalid'],['Sessions','session-b','b@test.invalid'],['GuestGrants','guest',{WorkspaceID:a}],
    ['AgentConnectionKeys',a,marker],['AgentConnectionThreads',a,{}],['GitTokens',a,{secret:marker}],['TelegramBots',a+':sam',{EncryptedToken:marker}],
  ] as [string,string,unknown][]) await db.query(`INSERT INTO "${schema}".cowork_records VALUES($1,$2,$3)`,[kind,id,JSON.stringify(payload)]);
  await db.query(`INSERT INTO "${schema}".cowork_drive_items VALUES($1,'file',NULL,$3),($2,'file',NULL,'KEEP')`,[a,b,marker]);
  await db.query(`INSERT INTO "${schema}".cowork_drive_access VALUES($1,$2)`,[a,marker]);
  await db.query(`INSERT INTO "${cs}".connections(id,owner_id,google_subject,email,credential,kind) VALUES('connection_a','user_a','ga','a@test.invalid',$1,'gmail')`,[credential]);
  const store=new LibSQLStore({id:'erasure-test',url:`file:${stateDir}/memory.db`});await store.init();
  const memory=new Memory({storage:store});
  for(const w of [a,b]) await memory.saveThread({thread:{id:`cowork:${w}:default`,resourceId:w,title:'Synthetic',metadata:{workingMemory:w===a?marker:'KEEP'},createdAt:new Date(),updatedAt:new Date()}});
  const schedules = (await store.getStore('schedules'))!;
  const now = Date.now();
  const ids = new Map([a, b].map(workspace => [workspace, `schedule_cowork-${workspace}-${randomUUID()}`]));
  for (const [workspace, id] of ids) {
    await schedules.createSchedule({
      id, target: { type: 'workflow', workflowId: 'cowork-scheduled-action', resourceId: workspace },
      cron: '0 * * * *', status: 'active', nextFireAt: now + 60_000, createdAt: now, updatedAt: now,
      metadata: { title: workspace === a ? marker : 'KEEP' },
    });
    await schedules.recordTrigger({
      scheduleId: id, runId: `sched_${id}_${now}`, scheduledFireAt: now, actualFireAt: now, outcome: 'published',
    });
  }
  await store.close();
  const workflows=createClient({url:`file:${stateDir}/memory.db`});
  for (const workspace of [a,b]) await workflows.execute({
    sql: `INSERT INTO mastra_workflow_snapshot(workflow_name,run_id,snapshot,"createdAt","updatedAt")
      VALUES('agentic-loop',?,?,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`,
    args: [`cowork:${workspace}:${randomUUID()}`, JSON.stringify({ contents: workspace === a ? marker : 'KEEP' })],
  });
  for (const [workspace, id] of ids) await workflows.execute({
    sql: `INSERT INTO mastra_workflow_snapshot(workflow_name,run_id,snapshot,"createdAt","updatedAt")
      VALUES('cowork-scheduled-action',?,?,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`,
    args: [`sched_${id}_${now}`, JSON.stringify({ contents: workspace === a ? marker : 'KEEP' })],
  });
  workflows.close();
  const slack=createClient({url:`file:${stateDir}/slack-oauth.db`});
  await slack.execute('CREATE TABLE cowork_slack_configuration(workspace TEXT PRIMARY KEY,tokens TEXT)');
  await slack.execute({sql:'INSERT INTO cowork_slack_configuration VALUES(?,?),(?,?)',args:[a,marker,b,'KEEP']});slack.close();
  await mkdir(resolve(stateDir,'artifacts',task),{recursive:true});await writeFile(resolve(stateDir,'artifacts',task,'index.html'),marker);
  const options={workspace:a,databaseUrl:url,schema,connectionSchema:cs,stateDir,encryptionKey:key.toString('base64')};
  const dry=await eraseWorkspace(options);assert.equal(dry.executed,false);assert.equal(dry.memoryThreads,1);assert.equal(dry.credentials,1);
  await assert.rejects(eraseWorkspace({...options,execute:true}),/maintenance/);
  await assert.rejects(eraseWorkspace({...options,execute:true,confirmation:a,maintenance:true,revokeGoogle:async()=>{throw new Error('provider down');}}),/provider down/);
  assert.equal((await db.query(`SELECT count(*) FROM "${cs}".connections`)).rows[0].count,'1');
  let revoked=0;
  const result=await eraseWorkspace({...options,execute:true,confirmation:a,maintenance:true,revokeGoogle:async token=>{assert.equal(token,'synthetic-refresh');revoked++;}});
  assert.equal(result.executed,true);assert.equal(revoked,1);
  const records=await db.query(`SELECT kind,record_key,payload FROM "${schema}".cowork_records`);
  assert.equal(records.rows.length,3);assert(!JSON.stringify(records.rows).includes(marker));
  assert.equal((await db.query(`SELECT count(*) FROM "${cs}".connections`)).rows[0].count,'0');
  assert.equal((await db.query(`SELECT count(*) FROM "${schema}".cowork_drive_items`)).rows[0].count,'1');
  const sqlite=createClient({url:`file:${stateDir}/memory.db`});
  assert.equal((await sqlite.execute('SELECT count(*) AS n FROM mastra_threads')).rows[0].n,1);
  const remainingRuns = (await sqlite.execute('SELECT run_id FROM mastra_workflow_snapshot')).rows;
  assert.equal(remainingRuns.length, 2);
  assert.ok(remainingRuns.some(({ run_id }) => String(run_id).startsWith(`cowork:${b}:`)));
  assert.ok(remainingRuns.some(({ run_id }) => run_id === `sched_${ids.get(b)}_${now}`));
  assert.deepEqual((await sqlite.execute('SELECT id FROM mastra_schedules')).rows.map(row => row.id), [ids.get(b)]);
  assert.deepEqual((await sqlite.execute('SELECT schedule_id FROM mastra_schedule_triggers')).rows.map(row => row.schedule_id), [ids.get(b)]);
  assert.equal((await sqlite.execute({sql:'SELECT id FROM mastra_threads WHERE "resourceId"=?',args:[b]})).rows.length,1);sqlite.close();
  const kept=createClient({url:`file:${stateDir}/slack-oauth.db`});assert.equal((await kept.execute('SELECT tokens FROM cowork_slack_configuration')).rows[0].tokens,'KEEP');kept.close();
  await assert.rejects(readFile(resolve(stateDir,'artifacts',task,'index.html')));
  assert.equal(JSON.parse(await readFile(resolve(stateDir,'deletion-tombstones',a+'.json'),'utf8')).status,'active-stores-erased');
  assert.equal((await eraseWorkspace({...options,execute:true,confirmation:a,maintenance:true})).executed,true);
});
