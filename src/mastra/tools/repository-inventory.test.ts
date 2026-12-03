import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { AgentConnection } from './agent-connection.ts';
import { repositoryInventory, repositoryMetadata } from './repository-inventory.ts';

test('uses successful Agent Connections GitHub tools without workspace-token fallback', async (t) => {
  const calls: { name: string; arguments?: Record<string, unknown> }[] = [];
  const originalFetch = globalThis.fetch;
  let directRequests = 0;
  globalThis.fetch = async () => {
    directRequests++;
    throw new Error('Direct repository requests must not run after Agent Connections succeeds.');
  };
  t.after(() => { globalThis.fetch = originalFetch; });

  const connection: AgentConnection = {
    hasTools: (...names) => names.every((name) => [
      'github_list_installations', 'github_list_repositories', 'github_get_repository',
    ].includes(name)),
    connect: async (use) => use({
      callTool: async (params) => {
        calls.push(params);
        if (params.name === 'list_connections') {
          return { content: [], structuredContent: { connections: [{ id: 'github-1', kind: 'github' }] } };
        }
        if (params.name === 'github_list_installations') {
          return { content: [], structuredContent: { data: { total_count: 1, installations: [{ id: 42 }] } } };
        }
        if (params.name === 'github_list_repositories') {
          return { content: [], structuredContent: { data: { total_count: 1, repositories: [{
            full_name: 'example/demo', html_url: 'https://github.com/example/demo',
          }] } } };
        }
        return { content: [], structuredContent: { data: {
          full_name: 'example/demo', html_url: 'https://github.com/example/demo',
          description: 'Demo repository', default_branch: 'main', private: true,
        } } };
      },
    }),
  };

  const inventory = repositoryInventory(connection, { github: 'legacy-token' });
  assert.ok(inventory.execute);
  assert.deepEqual(await inventory.execute({ provider: 'github' }), {
    sources: [{
      source: 'Agent Connections GitHub App', provider: 'github', count: 1, complete: true, truncated: false,
      repositories: [{ name: 'example/demo', url: 'https://github.com/example/demo' }],
    }],
  });

  const metadata = repositoryMetadata(connection, { github: 'legacy-token' });
  assert.ok(metadata.execute);
  assert.deepEqual(await metadata.execute({ url: 'https://github.com/example/demo' }), {
    source: 'Agent Connections GitHub App',
    repository: {
      full_name: 'example/demo', html_url: 'https://github.com/example/demo',
      description: 'Demo repository', default_branch: 'main', private: true,
    },
  });

  assert.equal(directRequests, 0);
  assert.deepEqual(calls.map(({ name }) => name), [
    'list_connections', 'github_list_installations', 'github_list_repositories',
    'list_connections', 'github_get_repository',
  ]);
  assert.deepEqual(calls.at(-1)?.arguments, {
    connection_id: 'github-1', owner: 'example', repo: 'demo',
  });
});

test('an empty Agent Connections inventory is a usable GitHub result', async (t) => {
  const fetch = t.mock.method(globalThis, 'fetch', async () => { throw new Error('Unexpected legacy token request'); });
  const connection: AgentConnection = {
    hasTools: () => true,
    connect: async (use) => use({
      callTool: async ({ name }) => ({
        content: [],
        structuredContent: name === 'list_connections'
          ? { connections: [{ id: 'github-1', kind: 'github' }] }
          : { data: { total_count: 0, installations: [] } },
      }),
    }),
  };
  const tool = repositoryInventory(connection, { github: 'legacy-github', gitlab: 'legacy-gitlab' });
  assert.deepEqual(await tool.execute?.({}), {
    sources: [{ source: 'Agent Connections GitHub App', provider: 'github', count: 0, complete: true, truncated: false, repositories: [] }],
  });
  assert.equal(fetch.mock.callCount(), 0);
});

test('uses a saved workspace token when Agent Connections cannot provide an inventory', async (t) => {
  const fetch = t.mock.method(globalThis, 'fetch', async () => Response.json([
    { full_name: 'legacy/demo', html_url: 'https://github.com/legacy/demo' },
  ]));
  const connection: AgentConnection = {
    hasTools: () => true,
    connect: async (use) => use({
      callTool: async () => ({ content: [], structuredContent: { connections: [] } }),
    }),
  };
  const tool = repositoryInventory(connection, { github: 'legacy-github' });
  assert.deepEqual(await tool.execute?.({ provider: 'github' }), {
    sources: [{
      source: 'Cowork workspace token', provider: 'github', count: 1, complete: true, truncated: false,
      repositories: [{ name: 'legacy/demo', url: 'https://github.com/legacy/demo' }],
    }],
  });
  assert.equal(fetch.mock.callCount(), 1);
});
