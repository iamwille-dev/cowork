'use client';

import { Button } from './button';
import { Input } from './input';
import { useCallback, useEffect, useMemo, useRef, useState, type FormEvent } from 'react';
import Image from 'next/image';
import { ArrowLeftIcon, ArrowRightIcon } from '@heroicons/react/24/outline';
import { SlackCallbackNotice, SlackConnectionForm, TelegramConnectionForm } from '../../settings';
import type { AgentChannel, WorkspaceAgent } from '../lib/workspace-agents';
import { api } from './api';
import { ManagedConnections, saveConnectionKey, type AgentGrants, type CoworkerSetupStatus } from './managed-connections';
import { AgentPicker, SetupProgress, agentCatalog, type AgentChoices } from './agent-picker';
import {
  coworkerSetupProfiles, coworkerSetupReady, type CoworkerSetupState,
} from '../lib/coworker-setup';
import catalogStyles from './connection-catalog.module.css';
type Setup = {
  workspace?: { Agents?: WorkspaceAgent[]; OnboardingStep?: 'tools' | 'channels' };
  LinkRequired?: boolean;
  Imported?: boolean;
  NewWorkspace?: boolean;
};

export function WorkspaceOnboarding<T extends Setup>({ setup, busy, save, configured, managed, grants, saveGrants, invitation }: {
  setup?: T;
  busy: boolean;
  save: (input: object) => Promise<boolean>;
  configured: boolean;
  managed: boolean;
  grants: AgentGrants;
  saveGrants: (value: AgentGrants) => void;
  invitation?: string;
}) {
  const [entry, setEntry] = useState<Setup>();
  const [lookupError, setLookupError] = useState('');
  const [attempt, setAttempt] = useState(0);
  const [join, setJoin] = useState(false);
  const [choices, setChoices] = useState<AgentChoices>({});
  const [channel, setChannel] = useState<AgentChannel>('cowork');
  const [keyOpen, setKeyOpen] = useState(false);
  const [keyBusy, setKeyBusy] = useState(false);
  const [keyError, setKeyError] = useState('');
  const [keySaved, setKeySaved] = useState(false);
  const [toolBusy, setToolBusy] = useState(false);
  const [setupStates, setSetupStates] = useState<CoworkerSetupState[]>([]);
  const [connectedSlack, setConnectedSlack] = useState<Record<string, boolean>>({});
  const [connectedTelegram, setConnectedTelegram] = useState<Record<string, boolean>>({});
  const heading = useRef<HTMLHeadingElement>(null);
  const stage = setup?.workspace?.OnboardingStep;
  const workspaceAgents = setup?.workspace?.Agents;
  const agents = workspaceAgents ?? [];
  const setupProfiles = useMemo(() => coworkerSetupProfiles(workspaceAgents ?? []), [workspaceAgents]);
  const requiredCount = setupProfiles.reduce((count, { requirements }) => count + requirements.length, 0);
  const toolsReady = requiredCount === 0 || (setupStates.length === requiredCount && coworkerSetupReady(setupStates));
  const canContinue = toolsReady && !busy && !keyBusy && !toolBusy;
  const setupCopy = setupProfiles[0];
  const updateSetupStates = useCallback(({ states }: CoworkerSetupStatus) => {
    setSetupStates((current) => current.join() === states.join() ? current : states);
  }, []);

  useEffect(() => {
    if (setup) return;
    let canceled = false;
    setLookupError('');
    api<Setup>('onboarding').then(
      (value) => { if (!canceled) setEntry(value); },
      (error: Error) => { if (!canceled) setLookupError(error.message); },
    );
    return () => { canceled = true; };
  }, [setup, attempt]);

  useEffect(() => {
    if (stage === 'channels' && new URLSearchParams(window.location.search).has('slack')) setChannel('slack');
    if (stage) heading.current?.focus();
  }, [stage]);

  const channelReady = channel === 'cowork' || (channel === 'slack'
    ? agents.some(({ ID }) => connectedSlack[ID])
    : Object.values(connectedTelegram).some(Boolean));

  const submit = (event: FormEvent<HTMLFormElement>, action: (form: FormData) => void) => {
    event.preventDefault();
    action(new FormData(event.currentTarget));
  };

  async function saveExistingKey(data: FormData) {
    setKeyBusy(true);
    setKeyError('');
    try {
      await saveConnectionKey(String(data.get('Key') ?? ''));
      setKeySaved(true);
      setKeyOpen(false);
    } catch (error) {
      setKeyError((error as Error).message);
    } finally {
      setKeyBusy(false);
    }
  }

  if (!setup && !entry) return <section className="workspace-setup">
    {lookupError ? <>
      <p role="alert">{lookupError}</p>
      <Button variant="quiet" type="button" onClick={() => setAttempt((value) => value + 1)}>Try again</Button>
    </> : <p role="status">Loading workspace setup…</p>}
  </section>;

  if (!setup && entry?.LinkRequired && invitation) return <section className="workspace-setup">
    <h1>This account already has a workspace</h1>
    <p>Sign out and use the email address your teammate invited.</p>
  </section>;

  if (!setup && entry?.LinkRequired) return (
    <section className="workspace-setup">
      <header><h1>Open your existing workspace</h1>
        <p>{entry.Imported ? 'Continue to link your Clerk sign-in to your Cowork account.' : 'Confirm your previous Cowork password to link your existing account.'}</p></header>
      <form className="stack" onSubmit={(event) => submit(event, (data) => { void save({ Password: data.get('Password') }); })}>
        {!entry.Imported && <label>Previous Cowork password<Input autoComplete="off" name="Password" type="password" maxLength={128} required /></label>}
        <div><Button type="submit" disabled={busy}>Open workspace</Button></div>
      </form>
    </section>
  );

  if (stage === 'tools') return (
    <section className={catalogStyles.setup}>
      <header className={catalogStyles.intro}>
        <SetupProgress step="Setup" />
        <h1 ref={heading} tabIndex={-1}>{setupCopy?.title ?? 'Connect tools'}</h1>
        <p>{setupCopy?.description ?? 'Connect the apps your agents need. You can add more in Settings.'}</p>
      </header>
      <div className={catalogStyles.layout}>
        <ManagedConnections enabled={managed} agents={agents} grants={grants} onGrants={saveGrants} savingGrants={busy}
          keySaved={configured || keySaved} saveKey={async (value) => { await saveConnectionKey(value); setKeySaved(true); }}
          setupProfiles={setupProfiles} onSetupChange={updateSetupStates}
          onBusy={setToolBusy} onboarding />
        <aside className={catalogStyles.team} aria-label="Your agents">
          <header className={catalogStyles.teamHeader}><h2>Your agents</h2></header>
          <ul className={catalogStyles.teamList} role="list">
            {agents.map(({ ID, Name, Role }) => {
              const agent = agentCatalog.find(({ id }) => id === ID);
              return <li key={ID}>
                {agent && <Image src={agent.artwork} alt="" unoptimized />}
                <div><strong>{Name}</strong>{Name !== Role && <small>{Role}</small>}</div>
              </li>;
            })}
          </ul>
          <footer className={catalogStyles.teamFooter}>
            <Button type="button" disabled={!canContinue} aria-describedby={toolsReady ? undefined : 'setup-blocker'}
              onClick={() => { if (canContinue) void save({ Step: 'channels' }); }}>
              Continue to channels <ArrowRightIcon className="size-4" aria-hidden="true" />
            </Button>
            {!toolsReady && <p id="setup-blocker" className="text-sm text-[var(--muted)]">Complete the required connection and access steps to continue.</p>}
            {configured || keySaved ? <div><span className="status review" role="status">Agent Connections key saved</span></div>
              : keyOpen ? <form className="stack" onSubmit={(event) => submit(event, (data) => { void saveExistingKey(data); })}>
                <label>Agent Connections key
                  <Input name="Key" type="password" autoComplete="off" required placeholder="Paste your existing key" />
                </label>
                {keyError && <p role="alert">{keyError}</p>}
                <div><Button variant="quiet" type="submit" disabled={keyBusy}>Save key</Button></div>
              </form> : <Button variant="quiet" type="button" onClick={() => setKeyOpen(true)}>Use an existing key</Button>}
          </footer>
        </aside>
      </div>
    </section>
  );

  if (stage === 'channels') return (
    <section className="workspace-setup">
      <header>
        <SetupProgress step="Channels" />
        <h1 ref={heading} tabIndex={-1}>Where do you want to work?</h1>
        <p>Choose where to start a conversation with {agents.length === 1 ? agents[0].Name : 'your agents'}.</p>
      </header>
      <fieldset className="onboarding-roles">
        <legend className="sr-only">Conversation channel</legend>
        {([
          ['cowork', 'Cowork', 'Start a conversation here in your workspace.'],
          ['slack', 'Slack', 'Install the app to chat in Slack. Public channel threads appear in Cowork.'],
          ['telegram', 'Telegram', 'Connect a Telegram bot and choose a group.'],
        ] as const).map(([id, title, description]) => (
          <label key={id} className="onboarding-role">
            <span><strong>{title}</strong><small>{description}</small></span>
            <input type="radio" name="where-to-work" value={id} checked={channel === id} onChange={() => setChannel(id)} />
          </label>
        ))}
      </fieldset>
      {channel === 'slack' && <div className="setup-agents">
        <SlackCallbackNotice agents={agents.map(({ ID }) => ID)} />
        {agents.map((agent) => <SlackConnectionForm key={agent.ID} owner workspaceAgent={agent} onConnected={(value) => {
          setConnectedSlack((current) => current[agent.ID] === value ? current : { ...current, [agent.ID]: value });
        }} />)}
      </div>}
      {channel === 'telegram' && <div className="setup-agents">
        {agents.map((agent) => <TelegramConnectionForm key={agent.ID} owner workspaceAgent={agent} onConnected={(value) => {
          setConnectedTelegram((current) => current[agent.ID] === value ? current : { ...current, [agent.ID]: value });
        }} />)}
        {(['ada', 'sam'] as const).map((agent) => <TelegramConnectionForm key={'legacy:' + agent} owner agent={agent} existingOnly onConnected={(value) => {
          const id = 'legacy:' + agent;
          setConnectedTelegram((current) => current[id] === value ? current : { ...current, [id]: value });
        }} />)}
      </div>}
      <footer className="setup-controls">
        <Button disabled={busy || !channelReady} onClick={() => void save({ Step: 'complete', Channel: channel })}>
          {channel === 'cowork' ? 'Open conversations' : 'Finish setup'}
        </Button>
        {channel !== 'cowork' && <Button variant="quiet" disabled={busy} onClick={() => void save({ Step: 'complete', Channel: 'cowork' })}>Start in Cowork instead</Button>}
      </footer>
    </section>
  );

  if (invitation) return <section className="workspace-setup">
    <header><h1>Join your workspace</h1><p>Accept the invitation to start working with your team.</p></header>
    <div className="setup-controls">
      <Button type="button" disabled={busy} onClick={() => void save({ Invite: invitation })}>Join workspace</Button>
    </div>
  </section>;

  if (join) return (
    <section className="workspace-setup">
      <header><h1>Join your workspace</h1><p>Enter the invite code your teammate shared.</p></header>
      <form className="stack" onSubmit={(event) => submit(event, (data) => { void save({ Invite: data.get('Invite') }); })}>
        <label>Workspace invite code<Input name="Invite" required autoComplete="off" /></label>
        <footer className="setup-controls">
          <Button type="submit" disabled={busy}>Join workspace</Button>
          <Button variant="quiet" type="button" onClick={() => setJoin(false)}><ArrowLeftIcon className="size-4" aria-hidden="true" /> Back</Button>
        </footer>
      </form>
    </section>
  );

  return <AgentPicker choices={choices} setChoices={setChoices} busy={busy}
    join={() => setJoin(true)} continueSetup={(Agents) => { void save({ Agents }); }} />;
}
