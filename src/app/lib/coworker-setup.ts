import type { WorkspaceAgent } from './workspace-agents';

export type CoworkerSetupRequirement = {
  connector: 'agent-connections';
  provider: string;
  title: string;
  description: string;
};

type SetupDefinition = {
  type: string;
  title: string;
  description: string;
  requirements: readonly CoworkerSetupRequirement[];
};

export type CoworkerSetupProfile = SetupDefinition & { agent: WorkspaceAgent };
export type ConnectionSummary = { id: string; kind: string };
export type ProviderSummary = Partial<Record<string, boolean>>;
export type CoworkerSetupState = 'loading' | 'connector-unavailable' | 'provider-unavailable' |
  'accounts-unavailable' | 'not-connected' | 'not-granted' | 'saving' | 'ready';

const setupDefinitions = new Map<string, SetupDefinition>([
  ['developer', {
    type: 'developer',
    title: 'Set up your Developer coworker',
    description: 'Connect GitHub through Agent Connections and grant access so your Developer can work with your repositories.',
    requirements: [{
      connector: 'agent-connections',
      provider: 'github',
      title: 'GitHub',
      description: 'Choose which repositories your Developer can access. Repository requests appear in Settings → Activity.',
    }],
  }],
]);

export function coworkerSetupProfiles(agents: readonly WorkspaceAgent[]): CoworkerSetupProfile[] {
  return agents.flatMap((agent) => {
    const definition = setupDefinitions.get(agent.Role.toLowerCase());
    return definition ? [{ ...definition, agent }] : [];
  });
}

export function coworkerSetupState({
  requirement, agentId, enabled, providers, connections, grants, refreshing = false, saving = false,
}: {
  requirement: CoworkerSetupRequirement;
  agentId: string;
  enabled: boolean;
  providers: ProviderSummary | null | undefined;
  connections: readonly ConnectionSummary[] | null | undefined;
  grants: Record<string, string[]>;
  refreshing?: boolean;
  saving?: boolean;
}): CoworkerSetupState {
  if (!enabled) return 'connector-unavailable';
  if (refreshing || providers === undefined) return 'loading';
  if (providers === null) return 'connector-unavailable';
  if (!providers[requirement.provider]) return 'provider-unavailable';
  if (connections === undefined) return 'loading';
  if (connections === null) return 'accounts-unavailable';

  const accounts = connections.filter(({ kind }) => kind === requirement.provider);
  if (!accounts.length) return 'not-connected';
  if (saving) return 'saving';
  const granted = grants[agentId] ?? [];
  return accounts.some(({ id }) => granted.includes(id)) ? 'ready' : 'not-granted';
}

export function coworkerSetupReady(states: readonly CoworkerSetupState[]) {
  return states.every((state) => state === 'ready');
}
