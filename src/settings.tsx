import { Button, buttonClassName } from './app/components/button';
import { Input } from './app/components/input';
import { useEffect, useRef, useState, type ReactNode } from 'react';
import Link from 'next/link';
import { useClerk } from '@clerk/nextjs';
import { useClerkMode } from './app/components/clerk-auth';
import { channelAgents, channelAgentIds, type ChannelAgent } from './mastra/channels/agents';
import { api } from './app/components/api';
import { ManagedConnections, type AgentGrants } from './app/components/managed-connections';
import { SettingsAgents } from './app/components/settings-agents';
import { SocialConnections } from './app/components/social-connections';
import { MemberList, TeamInvitations } from './app/components/settings-team';
import type { TeamInvitation, TeamInvitationResult, TeamMember, TeamRole } from './app/lib/team';
import type { AgentMemory, AgentMemoryUpdate, AgentSetup, AgentUpdate, WorkspaceAgent } from './app/lib/workspace-agents';

const sections = [
  { id: 'account-security', title: 'Account security' },
  { id: 'appearance', title: 'Appearance' },
  { id: 'agents', title: 'Agents' },
  { id: 'members', title: 'Team' },
  { id: 'channels', title: 'Messaging channels' },
  { id: 'agent-connection', title: 'Agent Connection' },
  { id: 'git-tokens', title: 'Git tokens' },
] as const;

const gitProviders = { github: 'GitHub', gitlab: 'GitLab' } as const;
export type GitProvider = keyof typeof gitProviders;
type Theme = 'light' | 'dark';

type SettingsProps = {
  theme: Theme;
  members: TeamMember[];
  viewerId: string;
  teamInvites: TeamInvitation[];
  createInvite: (email: string, role: TeamRole) => Promise<TeamInvitationResult | undefined>;
  revokeInvite: (id: string) => Promise<boolean>;
  changeRole: (id: string, role: TeamRole) => void;
  owner: boolean;
  agents: WorkspaceAgent[];
  agentMemories: Record<string, AgentMemory>;
  saveAgentMemory: (input: AgentMemoryUpdate, onError: (message: string) => void) => Promise<boolean>;
  busy: boolean;
  addAgent: (input: AgentSetup, onError: (message: string) => void) => Promise<boolean>;
  updateAgent: (input: AgentUpdate, onError: (message: string) => void) => Promise<boolean>;
  removeAgent: (id: string, onError: (message: string) => void) => Promise<boolean>;
  channels: Partial<Record<'WhatsApp' | 'Telegram', string>>;
  changeTheme: (theme: Theme) => void;
  saveChannel: (provider: 'WhatsApp', destination: string, button: HTMLButtonElement) => void;
  agentConnection: { enabled: boolean; hasKey: boolean };
  managedConnections?: { agents: WorkspaceAgent[]; grants: AgentGrants; busy: boolean; saveGrants: (value: AgentGrants) => void };
  saveAgentConnection: (settings: { Enabled: boolean; Key?: string; RemoveKey?: boolean }) => Promise<boolean>;
  gitTokenStatus: Partial<Record<GitProvider, boolean>>;
  saveGitToken: (settings: { Provider: GitProvider; Token?: string; Remove?: boolean }) => Promise<boolean>;
};

function SettingsSection({ title, description, children }: { title: string; description: string; children: ReactNode }) {
  return (
    <section className="settings-form-section settings-form-row">
      <div>
        <h2>{title}</h2>
        <p>{description}</p>
      </div>
      <div className="settings-form-body">{children}</div>
    </section>
  );
}

function SettingsIntro({ title, description }: { title: string; description: string }) {
  return <header className="settings-form-section">
    <h2>{title}</h2>
    <p>{description}</p>
  </header>;
}

function SettingsGroup({ id, title, logo, children }: {
  id: string; title: string; logo?: 'slack' | 'telegram' | 'whatsapp'; children: ReactNode;
}) {
  return <section className="settings-form-section settings-form-row" aria-labelledby={id}>
    <h3 id={id}>
      {logo && <span className="settings-group-icon" data-provider={logo} aria-hidden="true" />}
      {title}
    </h3>
    <div className="settings-form-body">{children}</div>
  </section>;
}

function ThemeOptions({ theme, changeTheme }: Pick<SettingsProps, 'theme' | 'changeTheme'>) {
  return (
    <div className="theme-options grid grid-cols-2 gap-3" role="group" aria-label="Color theme">
      {(['light', 'dark'] as const).map((choice) => (
        <button key={choice} type="button" aria-pressed={theme === choice} onClick={() => changeTheme(choice)}>
          <span className={`theme-preview theme-preview-${choice}`} aria-hidden="true"><i /><i /><i /></span>
          <strong>{choice === 'light' ? 'Light' : 'Dark'}</strong>
        </button>
      ))}
    </div>
  );
}

function ChannelForm({ provider, destination, owner, saveChannel }: {
  provider: 'WhatsApp'; destination: string; owner: boolean; saveChannel: SettingsProps['saveChannel'];
}) {
  const submit = useRef<HTMLButtonElement>(null);
  return (
    <form className="settings-channel-form flex flex-wrap items-end gap-3" onSubmit={(event) => {
      event.preventDefault();
      if (owner && submit.current) {
        saveChannel(provider, String(new FormData(event.currentTarget).get('Destination') ?? ''), submit.current);
      }
    }}>
      <label className="min-w-0 flex-1">
        Destination
        <Input name="Destination" defaultValue={destination} readOnly={!owner} placeholder="Channel or conversation ID" />
      </label>
      {owner && <Button type="submit" ref={submit}>Save</Button>}
    </form>
  );
}

type SlackConnection = {
  available: boolean;
  status: 'disconnected' | 'active';
  team?: string;
  appId?: string;
  teamId?: string;
  name?: string;
  needsToken?: boolean;
  needsVerification?: boolean;
  setupOrigin?: string;
};

function slackOutcome(outcome: string, name = 'The agent') {
  switch (outcome) {
    case 'connected': return { feedback: `${name} is connected to Slack.` };
    case 'canceled': return { error: 'Slack authorization was canceled. Select Add to Slack to try again.' };
    case 'conflict': return { error: 'Choose the Slack workspace already linked to this Cowork workspace, or disconnect the conflicting installation.' };
    case 'expired': return { error: 'Your Slack setup session expired. Start again in this browser from Messaging channels.' };
    case 'permission': return { error: 'Sign in as a Cowork workspace administrator to finish connecting Slack.' };
    case 'rejected': return { error: 'Slack did not authorize the app. Check whether your Slack workspace requires an administrator to approve app installs, then try again.' };
    default: return { error: 'Cowork could not finish Slack setup. Start again in Messaging channels.' };
  }
}

function clearSlackOutcome(url: URL) {
  url.searchParams.delete('slack');
  url.searchParams.delete('agent');
  window.history.replaceState(window.history.state, '', url);
}

export function SlackCallbackNotice({ agents }: { agents: (string | undefined)[] }) {
  const [message, setMessage] = useState('');
  useEffect(() => {
    const url = new URL(window.location.href);
    const outcome = url.searchParams.get('slack');
    if (!outcome || (outcome !== 'unmatched' && agents.includes(url.searchParams.get('agent') ?? undefined))) return;
    setMessage('Cowork could not finish Slack setup. Start again in Messaging channels.');
    clearSlackOutcome(url);
  }, [agents]);
  return message ? <p role="alert">{message}</p> : null;
}

export function SlackConnectionForm({ owner, agent, workspaceAgent, existingOnly, onConnected }: {
  owner: boolean; agent?: ChannelAgent; workspaceAgent?: WorkspaceAgent; existingOnly?: boolean; onConnected?: (value: boolean) => void;
}) {
  const name = workspaceAgent?.Name ?? (agent ? channelAgents[agent].name : 'Cowork');
  const selection = workspaceAgent?.ID ?? agent;
  const endpoint = workspaceAgent ? 'slack/agents/' + encodeURIComponent(workspaceAgent.ID) : agent ? 'slack/' + agent : 'slack';
  const [connection, setConnection] = useState<SlackConnection>();
  const [busy, setBusy] = useState<'connect' | 'disconnect'>();
  const [error, setError] = useState('');
  const [feedback, setFeedback] = useState('');
  const [loadAttempt, setLoadAttempt] = useState(0);
  const [browserOrigin, setBrowserOrigin] = useState('');
  const refreshToken = useRef<HTMLInputElement>(null);

  useEffect(() => {
    let active = true;
    api<SlackConnection>(endpoint).then(
      (result) => { if (active) setConnection(result); },
      (failure: Error) => { if (active && !existingOnly) setError((current) => current || failure.message); },
    );
    return () => { active = false; };
  }, [endpoint, existingOnly, loadAttempt]);

  useEffect(() => {
    const url = new URL(window.location.href);
    setBrowserOrigin(url.origin);
    const outcome = url.searchParams.get('slack');
    if (!outcome || outcome === 'unmatched' || (url.searchParams.get('agent') ?? undefined) !== selection) return;
    clearSlackOutcome(url);
    const showOutcome = (value: string) => {
      const notice = slackOutcome(value, name);
      setFeedback(notice.feedback ?? '');
      setError(notice.error ?? '');
    };
    if (outcome !== 'complete') {
      showOutcome(outcome);
      return;
    }
    if (!owner) {
      showOutcome('permission');
      return;
    }
    setBusy('connect');
    api<{ outcome: string }>(endpoint, { action: 'complete' }, AbortSignal.timeout(20_000)).then(
      ({ outcome: result }) => showOutcome(result),
      (failure: Error) => setError(failure.message),
    ).finally(() => {
      setBusy(undefined);
      setLoadAttempt((previous) => previous + 1);
    });
  }, [endpoint, name, owner, selection]);

  async function update(action: 'connect' | 'disconnect') {
    setBusy(action);
    setError('');
    setFeedback('');
    try {
      if (action === 'connect') {
        const { authorizationUrl } = await api<{ authorizationUrl: string }>(endpoint, {
          action, refreshToken: refreshToken.current?.value.trim() || undefined,
        }, AbortSignal.timeout(35_000));
        const oauth = URL.parse(authorizationUrl);
        if (oauth?.origin !== 'https://slack.com' || oauth.pathname !== '/oauth/v2/authorize') {
          throw new Error('Cowork did not receive a Slack authorization link. Try again.');
        }
        window.location.assign(oauth.href);
        if (refreshToken.current) refreshToken.current.value = '';
        return;
      }
      setConnection(await api<SlackConnection>(endpoint, { action }));
      setFeedback('Slack disconnected.');
      setLoadAttempt((previous) => previous + 1);
    } catch (failure) {
      const timedOut = failure instanceof DOMException && failure.name === 'TimeoutError';
      setError(timedOut ? 'Slack setup took too long. Try again in a moment.' : (failure as Error).message);
      setLoadAttempt((previous) => previous + 1);
    } finally {
      setBusy(undefined);
    }
  }

  const connected = connection?.status === 'active';
  useEffect(() => { onConnected?.(connected); }, [onConnected, connected]);
  if (existingOnly && !connected && !feedback && !error) return null;
  const appName = connection?.name ?? name;
  const role = workspaceAgent?.Role ?? (agent ? channelAgents[agent].role : undefined);
  const setupLink = connection?.setupOrigin && browserOrigin && browserOrigin !== connection.setupOrigin
    ? new URL('/settings?section=channels', connection.setupOrigin).href
    : undefined;
  const canConnect = owner && connection?.available && !connected && !existingOnly;
  const slackLink = connection?.appId && connection.teamId
    ? 'https://slack.com/app_redirect?' + new URLSearchParams({ app: connection.appId, team: connection.teamId })
    : undefined;
  return (
    <div className="stack">
      <h4 className="font-semibold">{role ? `${name} · ${role}` : name}</h4>
      <p>{connected
        ? `Connected to ${connection.team}. DM ${appName}, or invite the app to a channel and mention it by name.`
        : connection && !connection.available
          ? 'Slack setup is unavailable on this deployment.'
          : owner ? `Add ${name} to Slack to chat in a DM or channel.` : 'Your workspace owner can connect Slack.'}</p>
      {feedback && <p role="status">{feedback}</p>}
      {owner && connection?.needsVerification && connection.appId && (
        <p>Verify the Events API request URL under App Manifest in <a href={`https://api.slack.com/apps/${encodeURIComponent(connection.appId)}`} target="_blank" rel="noreferrer">Slack app settings</a>.</p>
      )}
      {canConnect && (setupLink
        ? <p><a href={setupLink}>Open Cowork on {new URL(setupLink).host} to add {name} to Slack.</a></p>
        : <form className="stack" onSubmit={(event) => {
          event.preventDefault();
          if (!busy) void update('connect');
        }}>
          {workspaceAgent && connection.needsToken && <label>Slack app configuration refresh token
            <Input ref={refreshToken} type="password" autoComplete="off" placeholder="xoxe-…" required disabled={Boolean(busy)} />
            <small>Copy the Refresh Token that starts with xoxe- from Your App Configuration Tokens. Cowork can reuse it for your other agents. <a href="https://api.slack.com/apps" target="_blank" rel="noreferrer">Open Slack app settings</a></small>
          </label>}
          {error && <p role="alert">{error}</p>}
          <div><Button type="submit" disabled={Boolean(busy)}>{busy === 'connect' ? 'Opening Slack…' : `Add ${name} to Slack`}</Button></div>
        </form>)}
      {error && (!canConnect || setupLink) && <p role="alert">{error}</p>}
      <div className="flex flex-wrap items-center gap-3">
        {slackLink && <a className={buttonClassName('primary')} data-button-variant="primary" href={slackLink}>Open Slack</a>}
        {owner && connected &&
          <Button variant="quiet" type="button" disabled={Boolean(busy)} onClick={() => void update('disconnect')}>
            {busy === 'disconnect' ? 'Disconnecting…' : `Disconnect ${name} from Slack`}
          </Button>}
        {!connection && (error
          ? <Button variant="quiet" type="button" onClick={() => { setError(''); setLoadAttempt((previous) => previous + 1); }}>Retry</Button>
          : <span role="status">Checking Slack connection…</span>)}
      </div>

    </div>
  );
}

type TelegramConnection = { configured: boolean; connected: boolean; username: string; groupTitle: string; groupLink: string };

export function TelegramConnectionForm({ owner, workspaceAgent, agent, existingOnly, onConnected }: {
  owner: boolean;
  workspaceAgent?: WorkspaceAgent;
  agent?: ChannelAgent;
  existingOnly?: boolean;
  onConnected?: (connected: boolean) => void;
}) {
  const binding = workspaceAgent ? `agent:${workspaceAgent.ID}` : agent ?? '';
  const name = workspaceAgent?.Name ?? (agent ? channelAgents[agent].name : 'Cowork');
  const endpoint = 'telegram?agent=' + encodeURIComponent(binding);
  const [connection, setConnection] = useState<TelegramConnection>();
  const [attempt, setAttempt] = useState(0);
  const [busy, setBusy] = useState<'connect' | 'disconnect' | 'link'>();
  const [error, setError] = useState('');
  const token = useRef<HTMLInputElement>(null);
  const waiting = owner && Boolean(connection?.groupLink);

  useEffect(() => {
    let canceled = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    async function load() {
      try {
        const value = await api<TelegramConnection>(endpoint);
        if (canceled) return;
        setConnection(value);
        if (owner && value.groupLink) timer = setTimeout(load, 2_000);
      } catch (error) {
        if (canceled) return;
        if (waiting) timer = setTimeout(load, 3_000);
        else setError((error as Error).message);
      }
    }
    void load();
    return () => { canceled = true; clearTimeout(timer); };
  }, [endpoint, owner, attempt, waiting]);

  useEffect(() => {
    if (connection) onConnected?.(connection.connected);
  }, [connection, onConnected]);

  async function update(action: NonNullable<typeof busy>, value?: string) {
    setBusy(action);
    setError('');
    try {
      const next = await api<TelegramConnection>('telegram', { Agent: binding, Action: action, ...(value && { Token: value }) });
      setConnection(next);
      if (token.current) token.current.value = '';
      setAttempt((previous) => previous + 1);
    } catch (error) {
      setError((error as Error).message);
    } finally {
      setBusy(undefined);
    }
  }

  if (existingOnly && !connection?.username) return null;
  return <div className="grid gap-y-3">
    <h4 className="font-semibold">{name}</h4>
    {connection ? <>
      {connection.connected && <p role="status">
        <strong>Connected{connection.groupTitle ? ' to ' + connection.groupTitle : ''}</strong> · @{connection.username}
      </p>}
      {connection.connected && <p>Send <code>/ask@{connection.username}</code> followed by a message, or reply to the bot in Telegram.</p>}
      {connection.username && !connection.connected && <p role="status">Bot @{connection.username} is ready. Choose a group to finish connecting. Messages the bot receives there appear in Cowork.</p>}
      {!connection.configured && owner && <p role="status">Telegram setup is unavailable on this Cowork server.</p>}
      {!connection.username && !owner && <p>A workspace owner can connect this agent to Telegram.</p>}
      {!connection.username && owner && connection.configured && <form className="settings-channel-form grid gap-y-3" onSubmit={(event) => {
        event.preventDefault();
        void update('connect', token.current?.value.trim());
      }}>
        <p>Open <a className="underline underline-offset-2" href="https://t.me/BotFather" target="_blank" rel="noreferrer">BotFather</a>, send <code>/newbot</code>, and paste the token here.</p>
        <label>BotFather token
          <Input ref={token} name="Token" type="password" autoComplete="off" required placeholder="Paste bot token" disabled={Boolean(busy)} />
        </label>
        <Button className="justify-self-start" type="submit" disabled={Boolean(busy)}>{busy === 'connect' ? 'Connecting…' : 'Connect bot'}</Button>
      </form>}
      {connection.username && owner && <div className="flex flex-wrap items-center gap-3">
        {connection.groupLink && <a className={buttonClassName('primary')} href={connection.groupLink} target="_blank" rel="noreferrer">Choose Telegram group</a>}
        {!connection.connected && !connection.groupLink && connection.configured &&
          <Button disabled={Boolean(busy)} onClick={() => void update('link')}>{busy === 'link' ? 'Generating…' : 'Get a new group link'}</Button>}
        <Button variant="quiet" disabled={Boolean(busy)} onClick={() => void update('disconnect')}>
          {busy === 'disconnect' ? 'Disconnecting…' : 'Disconnect bot'}
        </Button>
      </div>}
    </> : !error && <p role="status">Checking Telegram connection…</p>}
    {error && <p role="alert">{error}</p>}
    {!connection && error && <Button variant="quiet" className="justify-self-start" onClick={() => {
      setError('');
      setAttempt((previous) => previous + 1);
    }}>Retry</Button>}
  </div>;
}

function AgentConnectionForm({ owner, agentConnection, saveAgentConnection, managed }: Pick<SettingsProps, 'owner' | 'agentConnection' | 'saveAgentConnection'> & { managed: boolean }) {
  const [enabledDraft, setEnabledDraft] = useState<boolean>();
  const enabled = enabledDraft ?? agentConnection.enabled;
  const [saving, setSaving] = useState(false);
  const keyInput = useRef<HTMLInputElement>(null);

  async function save(removeKey = false) {
    setSaving(true);
    try {
      const saved = await saveAgentConnection(removeKey
        ? { Enabled: false, RemoveKey: true }
        : { Enabled: enabled, Key: keyInput.current?.value });
      if (!saved) return;
      setEnabledDraft(undefined);
      if (keyInput.current) keyInput.current.value = '';
    } finally {
      setSaving(false);
    }
  }

  if (!owner) return <p>{agentConnection.enabled ? 'Enabled' : 'Disabled'}. The workspace owner manages this connection.</p>;

  const keyControls = <div className="stack">
    <label>
      Workspace key
      <Input ref={keyInput} type="password" autoComplete="new-password" spellCheck={false} maxLength={268} disabled={saving}
        placeholder={agentConnection.hasKey ? 'Enter a replacement key' : 'Paste an existing Agent Connections key'} />
    </label>
    {!managed && !agentConnection.hasKey && <p className="text-sm">Leave this blank if your deployment supplies a workspace key.</p>}
    {agentConnection.hasKey && <Button variant="quiet" type="button" disabled={saving} onClick={() => void save(true)}>Remove key</Button>}
  </div>;
  return (
    <form className="grid gap-4" onSubmit={(event) => { event.preventDefault(); void save(); }}>
      <label className="flex items-center gap-2">
        <input className="!w-auto" type="checkbox" checked={enabled} disabled={saving} onChange={(event) => setEnabledDraft(event.target.checked)} />
        Enable connected tools in Cowork
      </label>
      {managed ? <details>
        <summary className="cursor-pointer">Use an existing workspace key</summary>
        {keyControls}
      </details> : keyControls}
      <div><Button type="submit" disabled={saving}>Save Agent Connections settings</Button></div>
    </form>
  );
}

function GitTokenForm({ provider, configured, owner, saveGitToken }: {
  provider: GitProvider; configured: boolean; owner: boolean; saveGitToken: SettingsProps['saveGitToken'];
}) {
  const [saving, setSaving] = useState(false);
  const input = useRef<HTMLInputElement>(null);

  async function save(remove = false) {
    setSaving(true);
    try {
      const saved = await saveGitToken(remove
        ? { Provider: provider, Remove: true }
        : { Provider: provider, Token: input.current?.value });
      if (saved && input.current) input.current.value = '';
    } finally {
      setSaving(false);
    }
  }

  const name = gitProviders[provider];
  if (!owner) return <p>{configured ? 'Token saved' : 'No token saved'}</p>;
  return (
    <form className="grid gap-3" onSubmit={(event) => { event.preventDefault(); void save(); }}>
      <label>
        {name} access token
        <Input ref={input} type="password" autoComplete="new-password" spellCheck={false} maxLength={1024}
          required disabled={saving} placeholder={configured ? 'Enter a new token to replace the saved token' : 'Paste an access token'} />
      </label>
      <div className="flex flex-wrap items-center gap-3">
        <Button type="submit" disabled={saving}>Save token</Button>
        {configured && <Button variant="quiet" type="button" disabled={saving} onClick={() => void save(true)}>Remove token</Button>}
        <span className="text-sm">{configured ? 'Token saved' : 'No token saved'}</span>
      </div>
    </form>
  );
}

function ClerkAccountSecurity() {
  const { openUserProfile } = useClerk();
  const [notice, setNotice] = useState('');
  const [working, setWorking] = useState(false);
  async function revokeOthers() {
    setWorking(true); setNotice('');
    try {
      const result = await api<{ revoked: number }>('security/revoke-other-sessions', {});
      setNotice(result.revoked ? 'Other devices have been signed out. This session is still active.' : 'There are no other active sessions.');
    } catch (error) { setNotice(error instanceof Error ? error.message : 'Could not end other sessions.'); }
    finally { setWorking(false); }
  }
  return <div className="space-y-3">
    <Button type="button" onClick={() => openUserProfile()}>Manage account security</Button>
    <p>After changing your password, you can sign out all other devices here.</p>
    <Button type="button" disabled={working} onClick={() => void revokeOthers()}>{working ? 'Signing out other devices…' : 'Sign out other devices'}</Button>
    {notice && <p role="status">{notice}</p>}
  </div>;
}

function AccountSecurity() {
  const mode = useClerkMode();
  return <SettingsSection title="Account security" description="Manage your sign-in methods and active sessions.">
    {mode === 'clerk' ? <ClerkAccountSecurity /> : <p>Account security is managed by your workspace administrator.</p>}
    <p>To request deletion of your account or workspace data, contact <a href="mailto:privacy@hirecowork.com">privacy@hirecowork.com</a>. We verify ownership before deleting shared workspace data.</p>
  </SettingsSection>;
}

export function Settings(props: SettingsProps) {
  const [active, setActive] = useState<(typeof sections)[number]['id']>('appearance');
  const settingsNav = useRef<HTMLElement>(null);
  useEffect(() => {
    const section = sections.find(({ id }) => id === new URLSearchParams(window.location.search).get('section'));
    if (section) setActive(section.id);
  }, []);
  function openSection(id: typeof active) {
    setActive(id);
    settingsNav.current?.querySelector<HTMLButtonElement>(`[data-section="${id}"]`)?.focus();
  }

  return (
    <div className="settings-page">
      <header className="settings-nav-header">
        <nav ref={settingsNav} aria-label="Settings sections">
          <ul role="list" className="flex flex-wrap gap-1 py-2">
            {sections.map((section) => (
              <li key={section.id}>
                <button type="button" data-section={section.id} onClick={() => setActive(section.id)} aria-current={active === section.id ? 'page' : undefined}>
                  {section.title}
                </button>
              </li>
            ))}
            {props.owner && props.managedConnections && <li><Link href="/settings/activity">Activity</Link></li>}
          </ul>
        </nav>
      </header>
      <div className="settings-content">
        {active === 'account-security' && <AccountSecurity />}
        {active === 'appearance' && (
          <SettingsSection title="Color theme" description="Choose how Cowork looks in this browser.">
            <ThemeOptions theme={props.theme} changeTheme={props.changeTheme} />
          </SettingsSection>
        )}
        {active === 'agents' && (
          <SettingsSection title="Workspace agents" description="These agents are available for conversations and task assignments.">
            <SettingsAgents agents={props.agents} owner={props.owner} busy={props.busy} addAgent={props.addAgent} updateAgent={props.updateAgent}
              memories={props.agentMemories} saveMemory={props.saveAgentMemory}
              removeAgent={props.removeAgent}
              openTools={props.managedConnections ? () => openSection('agent-connection') : undefined}
              openChannels={() => openSection('channels')} />
          </SettingsSection>
        )}
        {active === 'members' && (
          <>
            <SettingsSection title="Workspace members" description="People who can chat with your agent and access workspace tasks and reminders.">
              <MemberList members={props.members} viewerId={props.viewerId} busy={props.busy} changeRole={props.changeRole} />
            </SettingsSection>
            <SettingsSection title="Invite teammates" description="Email a single-use link to join your workspace. The link expires in seven days.">
              <TeamInvitations invitations={props.teamInvites} busy={props.busy}
                createInvite={props.createInvite} revokeInvite={props.revokeInvite} />
            </SettingsSection>
          </>
        )}
        {active === 'agent-connection' && (
          <>
            <SettingsIntro title="Agent Connections" description="Manage connected accounts and grant access to your agents. Use connected apps in conversations without guest access." />
            {props.owner && <SettingsGroup id="social-connection-settings" title="Social accounts">
              <SocialConnections agents={props.agents} />
            </SettingsGroup>}
            {props.owner && props.managedConnections && (
              <SettingsGroup id="connected-apps-settings" title="Connected apps">
                <ManagedConnections enabled agents={props.managedConnections.agents}
                  grants={props.managedConnections.grants} onGrants={props.managedConnections.saveGrants}
                  savingGrants={props.managedConnections.busy} keySaved={props.agentConnection.hasKey}
                  saveKey={async (key) => {
                    if (!await props.saveAgentConnection({ Enabled: true, Key: key })) {
                      throw new Error('Cowork could not save the workspace key.');
                    }
                  }} />
              </SettingsGroup>
            )}
            <SettingsGroup id="agent-connection-settings" title="Connection settings">
              <AgentConnectionForm owner={props.owner} agentConnection={props.agentConnection} saveAgentConnection={props.saveAgentConnection} managed={Boolean(props.managedConnections)} />
            </SettingsGroup>
          </>
        )}
        {active === 'git-tokens' && (
          <>
            <SettingsIntro title="Git provider access" description="Workspace administrators manage these tokens. Workspace members can ask the agent to read repositories the tokens can access in conversations without guests. Use tokens with read-only repository access." />
            {(['github', 'gitlab'] as const).map((provider) => (
              <SettingsGroup key={provider} id={`${provider}-token-settings`} title={gitProviders[provider]}>
                <GitTokenForm provider={provider} configured={Boolean(props.gitTokenStatus[provider])}
                  owner={props.owner} saveGitToken={props.saveGitToken} />
              </SettingsGroup>
            ))}
          </>
        )}
        {active === 'channels' && (
          <>
            <SettingsIntro title="Messaging channels" description="Connect your Cowork agent to the places your team chats." />
            <SettingsGroup id="slack-settings" title="Slack" logo="slack">
              <SlackCallbackNotice agents={[undefined, ...channelAgentIds, ...props.agents.map(({ ID }) => ID)]} />
              <div className="settings-provider-entries">
                {props.agents.filter(({ ID }) => ID).map((agent) => <SlackConnectionForm key={agent.ID} owner={props.owner} workspaceAgent={agent} />)}
                {channelAgentIds.map((agent) => <SlackConnectionForm key={agent} owner={props.owner} agent={agent} existingOnly />)}
                <SlackConnectionForm owner={props.owner} existingOnly />
              </div>
            </SettingsGroup>
            <SettingsGroup id="telegram-settings" title="Telegram" logo="telegram">
              <div className="settings-provider-entries">
                {props.agents.filter(({ ID }) => ID).map((agent) => <TelegramConnectionForm key={agent.ID} owner={props.owner} workspaceAgent={agent} />)}
                {(['ada', 'sam'] as const).map((agent) => <TelegramConnectionForm key={agent} owner={props.owner} agent={agent} existingOnly />)}
                <TelegramConnectionForm owner={props.owner} existingOnly />
              </div>
            </SettingsGroup>
            <SettingsGroup id="whatsapp-settings" title="WhatsApp" logo="whatsapp">
              <ChannelForm key={props.channels.WhatsApp} provider="WhatsApp" destination={props.channels.WhatsApp ?? ''}
                owner={props.owner} saveChannel={props.saveChannel} />
            </SettingsGroup>
          </>
        )}
      </div>
    </div>
  );
}
