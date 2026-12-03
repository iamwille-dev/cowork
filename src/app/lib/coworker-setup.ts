import type { WorkspaceAgent } from './workspace-agents';

export type CoworkerSetupRequirement = {
  connector: 'agent-connections';
  provider: 'github';
  title: string;
  description: string;
};

export type CoworkerSetupProfile = {
  agent: WorkspaceAgent;
  type: 'developer';
  title: string;
  description: string;
  requirements: CoworkerSetupRequirement[];
};

export type ConnectionSummary = { id: string; kind: string };
export type ProviderSummary = Partial<Record<'github', boolean>> | null | undefined;
export type CoworkerSetupState = 'loading' | 'unavailable' | 'not-connected' | 'not-granted' | 'saving' | 'ready';

const developerRequirement: CoworkerSetupRequirement = {
  connector: 'agent-connections',
  provider: 'github',
  title: 'Connect GitHub through Agent Connections',
  description: 'Connect a GitHub account, then allow your Developer coworker to use it. Repository requests are logged in Agent Connections.',
};

export function coworkerSetupProfiles(agents: WorkspaceAgent[]): CoworkerSetupProfile[] {
  return agents.flatMap((agent) => agent.Role.toLowerCase() === 'developer' ? [{
    agent,
    type: 'developer' as const,
    title: 'Set up your Developer coworker',
    description: 'Give your Developer secure, auditable access to the repositories it will work with.',
    requirements: [developerRequirement],
  }] : []);
}

export function coworkerSetupState({
  profile, enabled, providers, connections, grants, saving = false,
}: {
  profile: CoworkerSetupProfile;
  enabled: boolean;
  providers: ProviderSummary;
  connections: ConnectionSummary[] | undefined;
  grants: Record<string, string[]>;
  saving?: boolean;
}): CoworkerSetupState {
  if (!enabled || providers === null) return 'unavailable';
  if (providers === undefined || connections === undefined) return 'loading';
  if (!providers.github) return 'unavailable';
  const githubIDs = new Set(connections.filter(({ kind }) => kind === 'github').map(({ id }) => id));
  if (!githubIDs.size) return 'not-connected';
  if (saving) return 'saving';
  if (!(grants[profile.agent.ID] ?? []).some((id) => githubIDs.has(id))) return 'not-granted';
  return 'ready';
}

export function coworkerSetupReady(states: CoworkerSetupState[]) {
  return states.every((state) => state === 'ready');
}
