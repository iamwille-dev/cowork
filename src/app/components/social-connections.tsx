'use client';

import { useEffect, useRef, useState } from 'react';
import { api } from './api';
import { Button } from './button';
import type { WorkspaceAgent } from '../lib/workspace-agents';

const platforms = {
  instagram: 'Instagram',
  facebook: 'Facebook',
  tiktok: 'TikTok',
  linkedin: 'LinkedIn',
} as const;

type Platform = keyof typeof platforms;
type Resource = { ID: string; Label: string; AgentID: string; Unavailable: boolean; PostsVerified: boolean; AccountVerified: boolean };
type Connection = { ID: string; Platform: Platform; Status: string; Error: string; Resources: Resource[] };
type LegacyAccount = { ID: string; Kind: Platform; Label: string; Matches: string[] };
type SocialSettings = { providers: Record<Platform, boolean>; connections: Connection[]; legacy?: LegacyAccount[]; legacyError?: string };

export function SocialConnections({ agents }: { agents: WorkspaceAgent[] }) {
  const agent = agents.find(({ Role }) => /^social media(?: manager)?$/i.test(Role));
  const [settings, setSettings] = useState<SocialSettings>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const initialized = useRef(false);

  async function refresh() {
    try {
      setSettings(await api<SocialSettings>('social/connections'));
    } catch (failure) {
      setError((failure as Error).message);
    }
  }

  useEffect(() => {
    if (initialized.current) return;
    initialized.current = true;
    const url = new URL(window.location.href);
    const attempt = url.searchParams.get('social_attempt');
    if (!attempt) {
      void refresh();
      return;
    }
    const connectionID = url.searchParams.get('connected_account_id');
    const status = url.searchParams.get('status');
    for (const key of ['social_attempt', 'connected_account_id', 'status', 'user_id']) url.searchParams.delete(key);
    window.history.replaceState(window.history.state, '', url);
    setBusy(true);
    api<SocialSettings>('social/complete', { AttemptID: attempt, ConnectedAccountID: connectionID, Status: status }).then((saved) => {
      setSettings(saved);
      setNotice('Connection saved. Choose which social accounts the agent can read.');
    }, (failure: Error) => {
      setError(failure.message);
      void refresh();
    }).finally(() => setBusy(false));
  }, []);

  async function action(path: string, input: object) {
    setBusy(true);
    setError('');
    setNotice('');
    try {
      setSettings(await api<SocialSettings>('social/' + path, input));
    } catch (failure) {
      setError((failure as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function connect(platform: Platform) {
    setBusy(true);
    setError('');
    try {
      const { url } = await api<{ url: string }>('social/start', { Platform: platform });
      window.location.assign(url);
    } catch (failure) {
      setError((failure as Error).message);
      setBusy(false);
    }
  }

  return <div className="stack min-w-0">
    <p>Connect business and creator accounts through Composio. Grant your Social Media coworker read access to selected accounts for your workspace.</p>
    {error && <p role="alert" className="text-sm">{error}</p>}
    {notice && <p role="status" className="text-sm">{notice}</p>}
    {!agent && <p className="text-sm text-[var(--muted)]">Add a Social Media coworker to grant account access.</p>}
    {settings?.legacyError && <p className="text-sm text-[var(--muted)]">{settings.legacyError}</p>}
    {settings?.legacy?.length ? <section className="panel p-3 stack">
      <h3 className="font-medium">Legacy Meta accounts</h3>
      <p className="text-sm text-[var(--muted)]">Connect the same account through Composio first. Migrating will verify its published posts and retire the old direct connection and its grants.</p>
      {settings.legacy.map(legacy=><div key={legacy.ID} className="stack">
        <p className="font-medium">{platforms[legacy.Kind]} · {legacy.Label}</p>
        {legacy.Matches.length ? legacy.Matches.map(id=>{
          const match=settings.connections.flatMap(connection=>connection.Resources).find(resource=>resource.ID===id);
          return <div className="flex items-center justify-between gap-2" key={id}>
            <span>{match?.Label}</span>
            <Button variant="quiet" disabled={!agent || busy} onClick={()=>void action('migrate',{LegacyID:legacy.ID,ID:id,AgentID:agent?.ID})}>Verify and migrate</Button>
          </div>;
        }) : <p className="text-sm text-[var(--muted)]">Connect the matching Meta account through Composio to migrate.</p>}
      </div>)}
    </section> : null}
    {!settings && !error && <p role="status">Loading social connections…</p>}
    {!settings && error && <Button variant="quiet" onClick={() => void refresh()}>Retry</Button>}
    {settings && <div className="stack">
      {(Object.entries(platforms) as [Platform, string][]).map(([platform, name]) => <section className="panel p-3 stack" key={platform}>
        <div className="flex items-center justify-between gap-3">
          <h3 className="font-medium">{name}</h3>
          {settings.providers[platform]
            ? <Button variant="quiet" disabled={busy} onClick={() => void connect(platform)}>Connect</Button>
            : <span className="text-sm text-[var(--muted)]">Needs configuration</span>}
        </div>
        {settings.connections.filter((connection) => connection.Platform === platform).map((connection) => <div key={connection.ID} className="stack">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-sm capitalize">{connection.Status.replaceAll('_', ' ')}</span>
            <div className="flex gap-2">
              {connection.Status !== 'revoked' && <Button variant="quiet" disabled={busy} onClick={() => void action('refresh', { ID: connection.ID })}>Refresh accounts</Button>}
              {(connection.Status !== 'revoked' || connection.Error) && <Button variant="quiet" disabled={busy} onClick={() => void action('disconnect', { ID: connection.ID })}>{connection.Status === 'revoked' ? 'Retry cleanup' : 'Disconnect'}</Button>}
            </div>
          </div>
          {connection.Error && <p className="text-sm text-[var(--muted)]" role="status">{connection.Error}</p>}
          {connection.Status !== 'revoked' && connection.Resources.map((resource) => <div key={resource.ID} className="flex items-center justify-between gap-3">
            <span>{resource.Label}{resource.Unavailable && <span className="block text-sm text-[var(--muted)]">Unavailable</span>}
              {(resource.PostsVerified || resource.AccountVerified) && <span className="block text-sm text-[var(--muted)]">{[resource.PostsVerified && 'Published posts', resource.AccountVerified && 'Account data'].filter(Boolean).join(' · ')}</span>}
            </span>
            {resource.AgentID && resource.AgentID === agent?.ID
              ? <Button variant="quiet" disabled={busy} onClick={() => void action('grant', { ID: resource.ID, Enabled: false })}>Remove access</Button>
              : <Button disabled={!agent || busy || resource.Unavailable || connection.Status !== 'active'} onClick={() => void action('grant', { ID: resource.ID, AgentID: agent?.ID, Enabled: true })}>Verify and grant</Button>}
          </div>)}
        </div>)}
      </section>)}
    </div>}
  </div>;
}
