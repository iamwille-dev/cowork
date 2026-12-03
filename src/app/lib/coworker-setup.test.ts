import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  coworkerSetupProfiles, coworkerSetupReady, coworkerSetupState, type CoworkerSetupProfile,
} from './coworker-setup.ts';
import type { WorkspaceAgent } from './workspace-agents.ts';

const developer: WorkspaceAgent = { ID: 'developer', Role: 'Developer', Name: 'Ada' };
const github = { id: 'github-1', kind: 'github' };
const profile = coworkerSetupProfiles([developer])[0] as CoworkerSetupProfile;

function state(overrides: Partial<Parameters<typeof coworkerSetupState>[0]> = {}) {
  return coworkerSetupState({
    profile, enabled: true, providers: { github: true }, connections: [github], grants: {}, ...overrides,
  });
}

test('selects Developer setup profiles and ignores unsupported coworker types', () => {
  const productManager: WorkspaceAgent = { ID: 'product', Role: 'Product Manager', Name: 'Product Manager' };
  assert.deepEqual(coworkerSetupProfiles([productManager]), []);
  assert.deepEqual(coworkerSetupProfiles([productManager, developer]).map(({ type, agent, requirements }) => ({
    type, agent: agent.ID, connector: requirements[0]?.connector, provider: requirements[0]?.provider,
  })), [{ type: 'developer', agent: 'developer', connector: 'agent-connections', provider: 'github' }]);
});

test('reports loading and unavailable Agent Connections states', () => {
  assert.equal(state({ providers: undefined }), 'loading');
  assert.equal(state({ connections: undefined }), 'loading');
  assert.equal(state({ enabled: false }), 'unavailable');
  assert.equal(state({ providers: null }), 'unavailable');
  assert.equal(state({ providers: { github: false } }), 'unavailable');
});

test('requires a GitHub connection granted to the matching Developer', () => {
  assert.equal(state({ connections: [] }), 'not-connected');
  assert.equal(state(), 'not-granted');
  assert.equal(state({ grants: { other: ['github-1'] } }), 'not-granted');
  assert.equal(state({ connections: [github, { id: 'gmail-1', kind: 'gmail' }], grants: { developer: ['gmail-1'] } }), 'not-granted');
  assert.equal(state({ connections: [github], grants: { developer: ['missing'] } }), 'not-granted');
  assert.equal(state({ grants: { developer: ['github-1'] }, saving: true }), 'saving');
  assert.equal(state({ grants: { developer: ['github-1'] } }), 'ready');
});

test('all selected setup profiles must be ready', () => {
  assert.equal(coworkerSetupReady([]), true);
  assert.equal(coworkerSetupReady(['ready']), true);
  assert.equal(coworkerSetupReady(['ready', 'not-granted']), false);
});
