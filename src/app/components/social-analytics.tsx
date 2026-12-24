'use client';

import { useCallback, useEffect, useState } from 'react';
import { api } from './api';
import { Button } from './button';

type Observation = {
  PostRef: string;
  ObservedAt: string;
  Metrics: Record<string, number>;
  Coverage: string;
};
type AnalyticsAccount = {
  id: string;
  platform: string;
  label: string;
  agent: string;
  observations: Observation[];
};

type Quality = {check_name:string;status:string;expected_count:number;observed_count:number;window_end:string};
type Incident = { id: string; severity: string; class: string; reason: string; openedAt: string };
type Activity = {
  ConnectAttempts: number; Connected: number; ReadsSucceeded: number; ReadsPartial: number;
  ReadsFailed: number; ReadsBlocked: number; CrossChannelMessages: number; SlackDeliveriesConfirmed: number;
  Pending: number; Delivered: number; Failed: number; ExportConfigured: boolean;
};

function MetricValues({ observation }: { observation: Observation }) {
  return <div className="space-y-3">
    <p className="text-xs text-[var(--muted)]">Observed {new Date(observation.ObservedAt).toLocaleString()} · {observation.Coverage === 'available_post_fields' ? 'Post list metrics' : 'Available provider metrics'}</p>
    <dl className="grid grid-cols-2 gap-4 sm:grid-cols-3 lg:grid-cols-4">
      {Object.entries(observation.Metrics).sort(([a], [b]) => a.localeCompare(b)).map(([metric, value]) =>
        <div key={metric}>
          <dt className="capitalize text-sm text-[var(--muted)]">{metric.replaceAll('_', ' ')}</dt>
          <dd className="text-2xl font-semibold tabular-nums">{Number(value).toLocaleString()}</dd>
        </div>)}
    </dl>
  </div>;
}

export function SocialAnalytics({ viewerId }: { viewerId: string }) {
  const [accounts, setAccounts] = useState<AnalyticsAccount[]>();
  const [error, setError] = useState('');
  const [activity, setActivity] = useState<Activity>();
  const [incidents, setIncidents] = useState<Incident[]>([]);
  const [quality, setQuality] = useState<Quality[]>([]);
  const [operation, setOperation] = useState('');
  const [notice, setNotice] = useState('');
  const refresh = useCallback(async (signal?: AbortSignal) => {
    try {
      setError('');
      const result = await api<{ accounts: AnalyticsAccount[]; activity?: Activity; incidents?: Incident[]; quality?: Quality[] }>('social/analytics', undefined, signal);
      if (!signal?.aborted) {
        setAccounts(result.accounts);
        setActivity(result.activity);
        setIncidents(result.incidents ?? []);
        setQuality(result.quality ?? []);
      }
    } catch (error) {
      if (!signal?.aborted) {
        setAccounts(undefined);
        setActivity(undefined);
        setIncidents([]);
        setQuality([]);
        setError(error instanceof Error ? error.message : 'Could not load social analytics.');
      }
    }
  }, []);
  useEffect(() => {
    const controller = new AbortController();
    void refresh(controller.signal);
    return () => controller.abort();
  }, [refresh, viewerId]);

  async function administer(path: string, data: object, label: string) {
    setOperation(path);
    setNotice('');
    try {
      await api('social/' + path, data);
      await refresh();
      setNotice(label);
    } catch (failure) {
      setError(failure instanceof Error ? failure.message : 'Could not complete the action.');
    } finally {
      setOperation('');
    }
  }
  return <section className="page space-y-4">
    <div className="flex flex-wrap items-center justify-between gap-3">
      <p className="text-sm text-[var(--muted)]">Metrics reflect the latest available observations. Ask your social media coworker to retrieve fresh account or post metrics.</p>
      <Button variant="quiet" onClick={() => void refresh()}>Reload observations</Button>
    </div>
    {error && <p role="alert">{error}</p>}
    {!accounts && !error && <p role="status">Loading social analytics…</p>}
    {activity && <article className="panel p-5 space-y-4">
      <header>
        <h2 className="text-lg font-semibold">Workspace activity</h2>
        <p className="text-sm text-[var(--muted)]">Recorded events in the last seven days.</p>
      </header>
      <dl className="grid grid-cols-2 gap-4 sm:grid-cols-3 lg:grid-cols-4">
        {([
          ['Connection attempts', activity.ConnectAttempts], ['Connections completed', activity.Connected],
          ['Successful social reads', activity.ReadsSucceeded], ['Partial social reads', activity.ReadsPartial],
          ['Failed social reads', activity.ReadsFailed], ['Blocked social reads', activity.ReadsBlocked],
          ['Cross-channel follow-ups', activity.CrossChannelMessages], ['Confirmed Slack deliveries', activity.SlackDeliveriesConfirmed],
        ] as const).map(([label, value]) => <div key={label}>
          <dt className="text-sm text-[var(--muted)]">{label}</dt>
          <dd className="text-2xl font-semibold tabular-nums">{value.toLocaleString()}</dd>
        </div>)}
      </dl>
      <p className="text-sm border-t border-[var(--line)] pt-3">
        PostHog export {activity.ExportConfigured ? 'configured' : 'disabled'} · {activity.Pending} queued · {activity.Delivered} delivered · {activity.Failed} failed
      </p>
    </article>}
    {activity && <article className="panel p-5 space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h2 className="text-lg font-semibold">Tracking quality and safety</h2>
        <Button variant="quiet" disabled={Boolean(operation)} onClick={()=>void administer('quality/check', {}, 'Tracking quality checks recorded.')}>Run quality checks</Button>
      </div>
      {notice && <p role="status" className="text-sm">{notice}</p>}
      {quality.length>0 && <ul className="space-y-2 text-sm">
        {quality.map(check=><li key={check.check_name} className="flex items-center justify-between gap-3">
          <span className="capitalize">{check.check_name.replaceAll('_',' ')}</span>
          <span className="tabular-nums capitalize">{check.status} · {check.observed_count}/{check.expected_count}</span>
        </li>)}
      </ul>}
      {incidents.length === 0 && <p className="text-sm text-[var(--muted)]">No open safety incidents recorded.</p>}
      {incidents.map(incident=><div key={incident.id} className="border-t border-[var(--line)] pt-3 flex flex-wrap items-center justify-between gap-3">
        <div><p className="font-semibold capitalize">{incident.severity} · {incident.reason.replaceAll('_',' ')}</p><p className="text-xs text-[var(--muted)]">Opened {new Date(incident.openedAt).toLocaleString()}</p></div>
        <Button variant="quiet" disabled={Boolean(operation)} onClick={()=>{
          if (window.confirm('Confirm this incident has been reviewed and remediated.')) void administer('incident/resolve',{ID:incident.id},'Incident resolution recorded.');
        }}>Mark remediated</Button>
      </div>)}
    </article>}
    {accounts?.length === 0 && <div className="panel p-5">
      <h2 className="font-semibold">No social accounts available</h2>
      <p className="text-sm text-[var(--muted)]">A workspace administrator can connect social accounts and grant a Social Media coworker access in Settings.</p>
    </div>}
    {accounts?.map((account) => {
      const profile = account.observations.find(({ PostRef }) => !PostRef);
      const posts = account.observations.filter(({ PostRef }) => PostRef);
      return <article className="panel p-5 space-y-5" key={account.id}>
        <header>
          <p className="capitalize text-sm text-[var(--muted)]">{account.platform} · {account.agent}</p>
          <h2 className="text-xl font-semibold">{account.label}</h2>
        </header>
        <section className="space-y-3">
          <h3 className="font-semibold">Account metrics</h3>
          {profile ? <MetricValues observation={profile} /> : <p className="text-sm text-[var(--muted)]">No account metrics observed yet.</p>}
        </section>
        <section className="space-y-3 border-t border-[var(--line)] pt-4">
          <h3 className="font-semibold">Recently observed posts</h3>
          {posts.length === 0 && <p className="text-sm text-[var(--muted)]">No post metrics observed yet.</p>}
          {posts.map((post) => <div key={post.PostRef} className="rounded-lg border border-[var(--line)] p-3 space-y-2">
            <h4 className="text-sm font-medium">Post {post.PostRef.slice(0, 10)}</h4>
            <MetricValues observation={post} />
          </div>)}
        </section>
      </article>;
    })}
  </section>;
}
