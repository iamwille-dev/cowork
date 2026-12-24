'use client';

import { Button, buttonClassName } from './button';
import { Input, Textarea } from './input';
import { useCallback, useEffect, useRef, useState, useTransition, type FormEvent } from 'react';
import Link from 'next/link';
import { useRouter } from 'next/navigation';
import { useAuth, useClerk } from '@clerk/nextjs';
import { ArrowLeftIcon, PlusIcon, UserPlusIcon } from '@heroicons/react/24/outline';
import { WorkspaceGuestTopbar, WorkspaceShell } from '../../sidebar';
import { Conversation, type ActionApproval } from '../../chat';
import { ConversationIndex, threadRoute, type Message, type Thread } from '../../conversations';
import { ReminderCalendar } from '../../reminders';
import { Settings, type GitProvider } from '../../settings';
import { api, initials, localDay } from './api';
import { AuthForm, Modal } from './forms';
import { NewChatMenu } from './new-chat-menu';
import { Select } from './select';
import { SharedDrive } from './drive';
import { SocialAnalytics } from './social-analytics';
import { ClerkSignIn, useClerkMode } from './clerk-auth';
import type { AccountMode } from './account-access';
import { ConnectionActivity } from './managed-connections';
import { WorkspaceOnboarding } from './onboarding';
import { teamJoinPath, type TeamInvitation, type TeamInvitationResult, type TeamMember } from '../lib/team';
import type { AgentMemory, WorkspaceAgent } from '../lib/workspace-agents';
import { AssigneeOptions, TaskBoard, type ScheduleAction, type Task, type TaskAssignee, type TaskChanges } from './tasks';

type Reminder = { ID: string; Text: string; Due: string; Author: string; Done: boolean };
type WorkspaceData = {
  name: string;
  admin: boolean;
  defaultAgentId: string;
  agentConnectionHasKey?: boolean;
  agentMemories?: Record<string, AgentMemory>;
  managedConnections?: boolean;
  gitTokenStatus?: Partial<Record<GitProvider, boolean>>;
  viewerId: string;
  actionApprovals?: ActionApproval[];
  members: string[];
  directory: TeamMember[];
  teamInvites?: TeamInvitation[];
  threadInvitations: { ID: string; ThreadID: string; From: string }[];
  workspace: {
    AgentConnectionEnabled?: boolean;
    Agents?: WorkspaceAgent[];
    OnboardingStep?: 'tools' | 'channels';
    Role: string; Messages?: Message[]; Threads?: Thread[];
    Tasks?: Task[]; Reminders?: Reminder[]; Channels?: Record<string, string>;
  };
};
type View = 'conversations' | 'tasks' | 'reminders' | 'drive' | 'settings' | 'activity' | 'analytics';
type ModalName = 'invite' | 'task' | 'reminder' | 'edit-schedule' | 'cancel-schedule';

const titles: Record<View, string> = { conversations: 'Conversations', tasks: 'Tasks', reminders: 'Reminders', drive: 'Shared drive', settings: 'Workspace settings', activity: 'Activity', analytics: 'Social analytics' };
const descriptions: Record<View, string> = {
  conversations: 'Chat with your agent and keep your team in the loop.',
  tasks: 'See what’s planned, who owns it, and what’s ready for review.',
  reminders: 'See what’s coming up and keep track of follow-ups.',
  drive: 'Browse workspace files, folders, and task artifacts.',
  settings: 'Manage your workspace, teammates, and integrations.',
  activity: 'Review operations performed through Agent Connections.',
  analytics: 'Review available account and post metrics collected by your Social Media coworkers.',
};
const shellPages: Record<View, string> = { conversations: 'chat', settings: 'admin', activity: 'admin', tasks: 'tasks', reminders: 'reminders', drive: 'drive', analytics: 'analytics' };
const shellRoutes: Record<string, View> = { chat: 'conversations', admin: 'settings', tasks: 'tasks', reminders: 'reminders', drive: 'drive', analytics: 'analytics' };
const dataOf = (event: FormEvent<HTMLFormElement>) => {
  event.preventDefault();
  return Object.fromEntries(new FormData(event.currentTarget));
};

function scheduleLocalDue(task: Task) {
  if (!task.ScheduledFor) return '';
  const parts = new Intl.DateTimeFormat('en-CA', {
    timeZone: task.ScheduledTimeZone, year: 'numeric', month: '2-digit', day: '2-digit',
    hour: '2-digit', minute: '2-digit', hourCycle: 'h23',
  }).formatToParts(new Date(task.ScheduledFor));
  const fields = Object.fromEntries(parts.map(({ type, value }) => [type, value]));
  return `${fields.year}-${fields.month}-${fields.day}T${fields.hour}:${fields.minute}`;
}

function NewTaskForm({ assignees, busy, notice, submit }: {
  assignees: TaskAssignee[]; busy: boolean; notice: string;
  submit: (route: string, data: object) => void;
}) {
  const [assignee, setAssignee] = useState(assignees[0]?.value ?? '');
  const [timing, setTiming] = useState('planned');
  const person = assignees.find(({ value }) => value === assignee);
  const developer = person?.role === 'Developer';
  const timeZone = Intl.DateTimeFormat().resolvedOptions().timeZone;
  return <form className="stack" onSubmit={(event) => {
    const { Title, Brief, Repository, UI, Due, Recurrence } = dataOf(event);
    if (timing === 'scheduled') {
      submit('task/schedule', {
        Title, Brief, Assignee: assignee, Due: new Date(String(Due)).toISOString(), TimeZone: timeZone, Recurrence,
      });
      return;
    }
    submit('task', { Title, Brief, Assignee: assignee, Repository, UI: UI === 'on', PlanOnly: timing === 'planned' });
  }}>
    <label>Task title<Input name="Title" required maxLength={120} /></label>
    <label>Task brief<Textarea name="Brief" required maxLength={6000} rows={4} /></label>
    <label>Assignee<Select required value={assignee} onChange={(event) => {
      const next = assignees.find(({ value }) => value === event.target.value);
      setAssignee(event.target.value);
      if (next?.kind !== 'agent' || (timing === 'now' && next.role !== 'Developer')) setTiming('planned');
    }}><AssigneeOptions assignees={assignees} /></Select></label>
    {person?.kind === 'agent' && <label>Timing<Select value={timing} onChange={(event) => setTiming(event.target.value)}>
      <option value="planned">Queue for agent</option>
      {developer && <option value="now">Run now</option>}
      <option value="scheduled">Schedule for later</option>
    </Select></label>}
    {timing === 'scheduled' && <>
      <label>First run ({timeZone})<Input name="Due" type="datetime-local" required /></label>
      <label>Frequency<Select name="Recurrence" defaultValue="">
        <option value="">Once</option><option value="daily">Daily</option><option value="weekly">Weekly</option>
      </Select></label>
    </>}
    {developer && timing !== 'scheduled' && <>
      <label>Repository URL (optional)<Input name="Repository" type="url" maxLength={500} /></label>
      <label className="checkbox"><input name="UI" type="checkbox" defaultChecked={timing === 'now'} /> Include a UI screenshot</label>
    </>}
    <Button type="submit" className="justify-self-start" disabled={busy}>{busy ? 'Saving…' : timing === 'now' ? 'Run task' : timing === 'scheduled' ? 'Schedule task' : person?.kind === 'agent' ? 'Queue task' : 'Create task'}</Button>
    {notice && <p role="status">{notice}</p>}
  </form>;
}

type WorkspaceProps = { view: View; threadId?: string; initialMode?: AccountMode };
type WorkspaceAccessProps = WorkspaceProps & { invitation?: string };
const teamInviteStorage = 'cowork-team-invite';

function useWorkspaceTheme() {
  const [theme, setTheme] = useState<'light' | 'dark'>('light');
  useEffect(() => {
    if (document.documentElement.dataset.theme === 'dark') setTheme('dark');
  }, []);

  function changeTheme(value: 'light' | 'dark') {
    document.documentElement.dataset.theme = value;
    setTheme(value);
    try { localStorage.setItem('cowork-theme', value); } catch { /* Storage may be disabled. */ }
  }

  return { theme, changeTheme, toggleTheme: () => changeTheme(theme === 'dark' ? 'light' : 'dark') };
}

export function Workspace({ joiningTeam, ...props }: WorkspaceProps & { joiningTeam?: boolean }) {
  return joiningTeam ? <InvitedWorkspace {...props} /> : <WorkspaceAccess {...props} />;
}

function InvitedWorkspace(props: WorkspaceProps) {
  const [invitation, setInvitation] = useState<string | null>();
  useEffect(() => {
    const url = new URL(window.location.href);
    const fromLink = new URLSearchParams(url.hash.slice(1)).get('invite');
    let token = fromLink;
    try {
      if (fromLink !== null) {
        sessionStorage.setItem(teamInviteStorage, fromLink);
      } else {
        token = sessionStorage.getItem(teamInviteStorage);
      }
    } catch { /* Continue with the invitation in this tab. */ }
    if (fromLink !== null) {
      url.hash = '';
      window.history.replaceState(window.history.state, '', url);
    }
    setInvitation(token && /^team_[a-f0-9]{48}$/.test(token) ? token : null);
  }, []);
  if (invitation === undefined) return <main className="workspace-setup"><p role="status">Opening invitation…</p></main>;
  if (!invitation) return <main className="workspace-setup">
    <h1>Open your invitation link</h1>
    <p>Use the link your teammate shared to join their workspace.</p>
    <Link className={buttonClassName('quiet')} href="/conversations">Go to Cowork</Link>
  </main>;
  return <WorkspaceAccess {...props} invitation={invitation} />;
}

function WorkspaceAccess(props: WorkspaceAccessProps) {
  const mode = useClerkMode();
  if (mode === 'clerk') return <ClerkWorkspace {...props} />;
  if (mode === 'unavailable') return <main className="workspace-setup"><p role="alert">Cowork sign-in is unavailable on this deployment.</p></main>;
  return <WorkspaceContent {...props} />;
}

function ClerkWorkspace(props: WorkspaceAccessProps) {
  const { isLoaded, isSignedIn, userId } = useAuth();
  const { signOut } = useClerk();
  const { theme, toggleTheme } = useWorkspaceTheme();
  if (!isLoaded) return <main className="workspace-setup"><p role="status">Loading Cowork…</p></main>;
  if (!isSignedIn) return <>
    <WorkspaceGuestTopbar theme={theme} toggleTheme={toggleTheme} />
    <main><ClerkSignIn key={props.initialMode} initialMode={props.initialMode}
      invitationPath={props.invitation ? teamJoinPath : undefined} /></main>
  </>;
  return <WorkspaceContent key={userId} {...props} clerkSignOut={async () => {
      try { sessionStorage.removeItem(teamInviteStorage); } catch { /* Storage may be disabled. */ }
      // Clerk's hash router can restore its initial invitation fragment during
      // a client-side redirect. Replace the document after revocation so neither
      // that fragment nor the previous workspace's in-memory state survives.
      await signOut(() => {
        try { sessionStorage.removeItem(teamInviteStorage); } catch { /* Storage may be disabled. */ }
        window.location.replace('/conversations');
      });
    }} />;
}

function WorkspaceContent({ view, threadId, initialMode, invitation, clerkSignOut }: WorkspaceAccessProps & { clerkSignOut?: () => Promise<void> }) {
  const router = useRouter();
  const usesClerk = Boolean(clerkSignOut);
  const [openingChat, startChatTransition] = useTransition();
  const [state, setState] = useState<WorkspaceData | null>();
  const [needsSetup, setNeedsSetup] = useState(false);
  const [refreshProblem, setRefreshProblem] = useState<'auth' | 'connection' | null>(null);
  const [joinedTeam, setJoinedTeam] = useState(false);
  const { theme, changeTheme, toggleTheme } = useWorkspaceTheme();
  const [notice, setNotice] = useState('');
  const [taskAnnouncement, setTaskAnnouncement] = useState('');
  const [modal, setModal] = useState<ModalName | null>(null);
  const [schedule, setSchedule] = useState<Task | null>(null);
  const [busy, setBusy] = useState(false);
  const [inviteMode, setInviteMode] = useState<'email' | 'teammate'>('email');
  const [selectedDay, setSelectedDay] = useState(() => new Date());
  const [slackLink, setSlackLink] = useState<{ thread: string; code: string; expires: string }>();
  const pending = useRef(false);
  const refreshRequest = useRef<AbortController | null>(null);
  const lastFailure = useRef<typeof refreshProblem>(null);

  const cancelRefresh = useCallback(() => {
    const request = refreshRequest.current;
    refreshRequest.current = null;
    request?.abort();
  }, []);

  const clearRefreshProblem = useCallback(() => {
    lastFailure.current = null;
    setRefreshProblem(null);
  }, []);

  const acceptWorkspace = useCallback((data: WorkspaceData) => {
    setState(data);
    setNeedsSetup(false);
    clearRefreshProblem();
  }, [clearRefreshProblem]);

  const refresh = useCallback(async () => {
    if (pending.current || refreshRequest.current) return;
    const request = new AbortController();
    refreshRequest.current = request;
    const timeout = window.setTimeout(() => request.abort(), 12_000);
    try {
      const data = await api<WorkspaceData>('workspace', undefined, request.signal);
      if (refreshRequest.current !== request) return;
      acceptWorkspace(data);
    } catch (error) {
      if (refreshRequest.current !== request) return;
      const status = (error as { status?: number } | null)?.status;
      if (status === 428) {
        setState(null);
        setNeedsSetup(true);
        setModal(null);
        setSchedule(null);
        clearRefreshProblem();
        return;
      }
      const problem = status === 401 || status === 403 ? 'auth' : 'connection';
      if (problem === 'auth' && (!usesClerk || lastFailure.current === 'auth')) {
        setState(null);
        setNeedsSetup(false);
        setModal(null);
        setSchedule(null);
        setRefreshProblem(usesClerk ? 'auth' : null);
      } else if (lastFailure.current) {
        setRefreshProblem('connection');
      }
      lastFailure.current = problem;
    } finally {
      window.clearTimeout(timeout);
      if (refreshRequest.current === request) refreshRequest.current = null;
    }
  }, [acceptWorkspace, clearRefreshProblem, usesClerk]);

  useEffect(() => {
    const refreshIfVisible = () => { if (!document.hidden) void refresh(); };
    void refresh();
    const timer = window.setInterval(refreshIfVisible, 4000);
    document.addEventListener('visibilitychange', refreshIfVisible);
    window.addEventListener('online', refreshIfVisible);
    return () => {
      window.clearInterval(timer);
      document.removeEventListener('visibilitychange', refreshIfVisible);
      window.removeEventListener('online', refreshIfVisible);
      cancelRefresh();
    };
  }, [cancelRefresh, refresh]);

  async function run(action: () => Promise<void>, onError: (message: string) => void = setNotice) {
    if (pending.current) return false;
    pending.current = true;
    cancelRefresh();
    setBusy(true);
    setNotice('');
    try { await action(); return true; }
    catch (error) { onError((error as Error).message); return false; }
    finally { pending.current = false; setBusy(false); }
  }

  async function writeDecision(path: 'approval/decide' | 'task/review', data: object) {
    let message = 'Wait for the current workspace action to finish.';
    const saved = await run(async () => acceptWorkspace(await api<WorkspaceData>(path, data)), (error) => { message = error; });
    if (!saved) {
      void refresh();
      throw new Error(message);
    }
  }

  const write = async (path: string, data: object) => {
    const result = await api<WorkspaceData>(path, data);
    acceptWorkspace(result);
    return result;
  };

  const workspace = state?.workspace;
  const tasks = workspace?.Tasks ?? [];
  const threads: Thread[] = [{
    ID: '', Title: 'Workspace conversation', Author: workspace?.Messages?.[0]?.Author ?? '',
    Messages: workspace?.Messages ?? [],
  }, ...(workspace?.Threads ?? [])];
  const current = threadId === undefined ? undefined : threads.find(({ ID }) => ID === threadId);
  const agents = workspace?.Agents ?? [];
  const workspaceAgents = agents.length ? agents : [{ ID: '', Name: `${workspace?.Role || 'Workspace'} agent`, Role: workspace?.Role ?? '' }];
  const managedAgents = agents.filter(({ ID }) => ID !== '');
  const grants = Object.fromEntries(managedAgents.map(({ ID, ConnectionIDs }) => [ID, ConnectionIDs ?? []]));
  const saveGrants = (value: typeof grants) => {
    void run(async () => { await write('agent-grants', { Grants: value }); });
  };
  const selectedAgent = agents.find(({ ID }) => ID === current?.AgentID) ?? agents[0];
  const removedAgent = Boolean(current?.AgentID && !agents.some(({ ID }) => ID === current.AgentID));
  const invitations = state?.threadInvitations ?? [];
  const isOwner = state?.directory.some(({ ID, Role }) => ID === state.viewerId && Role === 'Owner') ?? false;
  const settingsRestricted = (view === 'settings' || view === 'activity') && !state?.admin;
  const teammates = state?.directory.filter(({ ID }) => ID !== state.viewerId) ?? [];
  const assignees: TaskAssignee[] = [
    ...workspaceAgents.map(({ ID, Name, Role }): TaskAssignee => ({ value: 'agent:' + ID, name: Name, kind: 'agent', role: Role })),
    ...(state?.directory ?? []).map(({ ID, Name }): TaskAssignee => ({ value: 'member:' + ID, name: Name, kind: 'member' })),
  ];
  const route = (id: string) => router.push(threadRoute(id));
  function startChat(AgentID: string, isPrivate = false) {
    if (pending.current || openingChat) return;
    startChatTransition(async () => {
      await run(async () => {
        const { workspace } = await write('thread', { AgentID, Private: isPrivate });
        const thread = workspace.Threads?.at(-1);
        if (!thread) throw new Error('Cowork could not open the new chat.');
        startChatTransition(() => route(thread.ID));
      });
    });
  }
  const close = () => { setModal(null); setSchedule(null); setNotice(''); };
  const scheduleDue = schedule ? scheduleLocalDue(schedule) : '';
  const contentMode = current ? 'chat' : view === 'conversations' ? 'chat-list' : view;

  function changeSchedule(action: ScheduleAction, task: Task, changes = {}) {
    return run(async () => {
      await write('task/schedule/update', { ...changes, ID: task.ID, Action: action });
      close();
      setNotice({ pause: 'Schedule paused.', resume: 'Schedule resumed.', edit: 'Schedule updated.', cancel: 'Schedule canceled.' }[action]);
    });
  }

  async function updateTask(task: Task, changes: TaskChanges) {
    setTaskAnnouncement('');
    const saved = await run(async () => {
      await write('task/update', { ID: task.ID, ExpectedStatus: task.Status, ...changes });
      setTaskAnnouncement(changes.Status ? `${changes.Title ?? task.Title} moved.` : 'Task updated.');
    });
    if (!saved) void refresh();
    return saved;
  }

  function finishJoining() {
    if (invitation) {
      setJoinedTeam(true);
      try { sessionStorage.removeItem(teamInviteStorage); } catch { /* Storage may be disabled. */ }
    }
    router.replace('/conversations');
  }

  const signOut = clerkSignOut ?? (async () => {
    await api('logout', {});
    setState(null);
    clearRefreshProblem();
    if (!invitation) router.push('/conversations');
  });

  const reconnecting = refreshProblem === 'connection' && (state || needsSetup)
    ? <div id="workspace-connection" role="status">Reconnecting to Cowork…</div>
    : null;
  if (invitation && joinedTeam) return <main className="workspace-setup"><p role="status">Opening your workspace…</p></main>;
  if (invitation && state) return <main className="workspace-setup">
    <header><h1>This account already has a workspace</h1><p>Sign out and use the email address your teammate invited.</p></header>
    {reconnecting}
    {notice && <p role="alert">{notice}</p>}
    <div className="setup-controls">
      <Button type="button" disabled={busy} onClick={() => void run(signOut)}>Sign out</Button>
      <Link className={buttonClassName('quiet')} href="/conversations">Open my workspace</Link>
    </div>
  </main>;

  if (clerkSignOut && (needsSetup || (isOwner && workspace?.OnboardingStep))) return (
    <main>
      <header className="setup-session">
        <Button variant="quiet" type="button" disabled={busy} onClick={() => void run(clerkSignOut)}>Sign out</Button>
      </header>
      {reconnecting}
      {notice && <div id="notice" role="alert">{notice}</div>}
      <WorkspaceOnboarding setup={state ?? undefined} busy={busy} configured={Boolean(state?.agentConnectionHasKey)} invitation={invitation}
        managed={Boolean(state?.managedConnections)} grants={grants} saveGrants={saveGrants}
        save={(settings) => run(async () => {
          const data = await write('onboarding', settings);
          if (invitation || !data.workspace.OnboardingStep) finishJoining();
        })}
      />
    </main>
  );

  const showLegacyAuth = state === null && !clerkSignOut;

  return <WorkspaceShell
    page={shellPages[view]} invitationCount={invitations.length} theme={theme} toggleTheme={toggleTheme}
    canManageSettings={Boolean(state?.admin)}
    account={state ? { name: state.name, initials: initials(state.name) } : undefined}
    agents={workspaceAgents} defaultAgentId={state?.defaultAgentId}
    navigate={(page) => router.push('/' + shellRoutes[page])}
    signOut={() => void run(signOut)}
    search={(query) => {
      const text = query.trim().toLowerCase();
      if (!text) return [];
      return [
        ...threads.filter((thread) => thread.Title.toLowerCase().includes(text)).map((thread) => ({ label: thread.Title, open: () => route(thread.ID) })),
        ...tasks.filter((task) => task.Title.toLowerCase().includes(text)).map((task) => ({ label: task.Title, open: () => router.push('/tasks') })),
      ].slice(0, 6);
    }}>
    <main data-view={contentMode}>
      {view === 'tasks' && <div className="sr-only" role="status">{taskAnnouncement}</div>}
      {reconnecting}
      {notice && !modal && !showLegacyAuth && <div id="notice" role="status">{notice}</div>}
      {state === undefined && !refreshProblem && <p className="p-6" role="status">Loading workspace…</p>}
      {!state && !showLegacyAuth && refreshProblem && <div className="workspace-setup">
        <p role="alert">{refreshProblem === 'auth'
          ? 'Cowork couldn’t verify your sign-in.'
          : 'Cowork couldn’t load your workspace. It will retry automatically.'}</p>
        <div className="setup-controls">
          <Button variant="quiet" type="button" disabled={busy} onClick={() => void refresh()}>Try again</Button>
          {clerkSignOut && <Button variant="quiet" type="button" disabled={busy} onClick={() => void run(clerkSignOut)}>Sign out</Button>}
        </div>
      </div>}
      {showLegacyAuth && <AuthForm initialMode={initialMode} invitation={invitation} busy={busy} notice={notice} clearNotice={() => setNotice('')}
        submit={(mode, data) => void run(async () => { await write(mode, data); if (invitation) finishJoining(); })} />}
      {state && workspace && <section id="workspace">
        <header className="workspace-header">
          <div><h1>{current?.Title || titles[view]}</h1>{threadId === undefined && !settingsRestricted && <p className="workspace-page-description">{descriptions[view]}</p>}{current && !current.PrivateMemberID && state.members.length > 1 && <span id="chat-members-count">{state.members.length} workspace members</span>}</div>
          <div className="flex flex-wrap justify-end gap-2">
            {view === 'conversations' && threadId === undefined && <NewChatMenu agents={workspaceAgents} busy={busy} opening={openingChat} onChoose={startChat} />}
            {view === 'conversations' && threadId !== undefined && <Button variant="quiet" onClick={() => router.push('/conversations')}>All conversations</Button>}
            {current && !current.PrivateMemberID && !current.TelegramTopic && !current.Slack && <Button onClick={() => { setInviteMode('email'); setModal('invite'); }}><UserPlusIcon className="size-4" aria-hidden="true" /> Invite people</Button>}
            {(state.admin || current?.PrivateMemberID === state.viewerId) && current?.AgentID && !removedAgent && !current.TelegramTopic && (!current.Slack || current.Slack.SharedState==='unlinked') && <Button variant="quiet" disabled={busy} onClick={() => void run(async () => {
              const result = await api<{ code: string; expires: string }>('thread/slack/link-code', { ID: current.ID });
              setSlackLink({ ...result, thread: current.ID });
            })}>Link Slack</Button>}
            {(state.admin || current?.PrivateMemberID === state.viewerId) && current?.Slack?.SharedState === 'pending' && <Button variant="quiet" disabled={busy} onClick={() => void run(async () => { await write('thread/slack/share', { ID: current.ID, Enabled: false }); setSlackLink(undefined); })}>Cancel link</Button>}
            {(state.admin || current?.PrivateMemberID === state.viewerId) && current?.Slack?.SharedState === 'pending' && <Button disabled={busy} onClick={() => void run(async () => { await write('thread/slack/share', { ID: current.ID, Enabled: true }); })}>{current.PrivateMemberID ? 'Confirm private link' : 'Share with workspace'}</Button>}
            {(state.admin || current?.PrivateMemberID === state.viewerId) && current?.Slack?.SharedState === 'active' && <Button variant="quiet" disabled={busy} onClick={() => void run(async () => { await write('thread/slack/share', { ID: current.ID, Enabled: false }); })}>Unlink Slack</Button>}
            {(state.admin || current?.PrivateMemberID === state.viewerId) && current?.Slack?.SharedState === 'active' && current.Messages?.some(message=>message.SlackDelivery==='unknown' && (!message.DeliveryBindingID || message.DeliveryBindingID===current.Slack?.BindingID)) && <Button variant="quiet" disabled={busy} onClick={()=>void run(async()=>{await write('thread/slack/reconcile',{ID:current.ID});setNotice('Slack delivery check queued.');})}>Check Slack delivery</Button>}
            {(state.admin || current?.PrivateMemberID === state.viewerId) && current?.Slack?.SharedState === 'active' && current.Messages?.some(message=>message.DeliveryRetrySafe && ['failed','blocked'].includes(message.SlackDelivery ?? '') && (!message.DeliveryBindingID || message.DeliveryBindingID===current.Slack?.BindingID)) && <Button variant="quiet" disabled={busy} onClick={()=>void run(async()=>{await write('thread/slack/reconcile',{ID:current.ID,RetryFailed:true});setNotice('Safe Slack delivery retries queued.');})}>Retry failed deliveries</Button>}
            {view === 'tasks' && <Button onClick={() => { setNotice(''); setModal('task'); }}><PlusIcon className="size-4" aria-hidden="true" /> New task</Button>}
            {view === 'activity' && state.admin && <Link className={buttonClassName('quiet')} href="/settings?section=agent-connection">
              <ArrowLeftIcon className="size-4" aria-hidden="true" /> Back to settings
            </Link>}
          </div>
        </header>
        {view === 'analytics' && <SocialAnalytics key={state.viewerId} viewerId={state.viewerId} />}
        {view === 'conversations' && <section id="chat" className="page">
          {current ? <div id="conversation-root">
            {current.PrivateMemberID && !current.Slack && <p className="text-sm text-[var(--muted)]">Private conversation · Only you can view this chat.</p>}
            {(!current.Slack || current.Slack.SharedState==='unlinked') && (state.admin || current.PrivateMemberID === state.viewerId) && slackLink?.thread === current.ID && <div className="panel p-4 space-y-2">
              <p className="font-semibold">Link this conversation to Slack</p>
              <p className="text-sm">{current.PrivateMemberID ? 'Open a one-to-one Slack DM with' : 'Mention'} {selectedAgent?.Name ?? 'your coworker'} {current.PrivateMemberID ? '' : 'in an internal private Slack thread'} and paste this command. Then confirm the link here.</p>
              <div className="flex flex-wrap items-center gap-2">
                <code className="select-all break-all text-sm">link this conversation to Cowork {slackLink.code}</code>
                <Button variant="quiet" onClick={() => void run(async () => { await navigator.clipboard.writeText('link this conversation to Cowork ' + slackLink.code); setNotice('Link command copied.'); })}>Copy command</Button>
              </div>
              <p className="text-xs text-[var(--muted)]">Expires {new Date(slackLink.expires).toLocaleTimeString()}. The same history stays in Cowork and new messages will appear in both places.</p>
            </div>}
            {current.Slack?.SharedState === 'pending' && <p role="status" className="panel p-3">{current.PrivateMemberID ? 'Confirm this link to synchronize your private Cowork conversation with your verified Slack DM.' : 'An administrator requested to share this private Slack thread. Confirm only if everyone in the Slack channel may receive future messages and agent replies, which can reference the existing Cowork history.'}</p>}
            {current.Slack?.SharedState === 'active' && <p className="text-sm text-[var(--muted)]">{current.PrivateMemberID ? 'Private conversation · Synchronized with your Slack DM.' : 'Shared with Slack · Messages are synchronized with the linked private channel.'}</p>}
            {current.Slack?.SharedState === 'unlinked' && <p className="text-sm text-[var(--muted)]">Slack unlinked · Continue this conversation in Cowork.</p>}
            <Conversation key={current.ID} role={selectedAgent?.Role ?? workspace.Role} agentName={selectedAgent?.Name} viewer={state.name} threadId={current.ID}
              readOnly={removedAgent || Boolean(current.TelegramTopic || (current.Slack && !['active', 'unlinked'].includes(current.Slack.SharedState ?? '')))} channel={current.Slack ? 'Slack' : current.TelegramTopic ? 'Telegram' : undefined}
              readOnlyMessage={removedAgent ? 'The agent for this conversation was removed. Start a new conversation to continue.' : undefined}
              messages={current.Messages ?? []} busy={busy} approvals={state.actionApprovals}
              decideApproval={(approval, decision) => writeDecision('approval/decide', { ID: approval.ID, ThreadID: current.ID, Decision: decision })}
              reviewTask={(task, decision, feedback) => writeDecision('task/review', { ID: task.ID, ThreadID: current.ID, Decision: decision, Feedback: feedback })}
              tasks={tasks.filter((task) => (!task.PrivateMemberID || task.PrivateMemberID===state.viewerId) && (task.ThreadID ?? '') === current.ID &&
                (task.Review || task.Status === 'Ready for review' || task.Status === 'Failed' || task.Status === 'Blocked'))}
              send={async (transport) => {
                await run(transport);
                await refresh();
              }} />
          </div> : threadId !== undefined ? <p className="p-6">Conversation not found.</p> : <>
            {invitations.length > 0 && <section className="panel thread-invitations">
              <h2>Conversation invitations</h2>
              <ul role="list">{invitations.map((invitation) => <li key={invitation.ID}>
                <div><strong>{threads.find(({ ID }) => ID === invitation.ThreadID)?.Title || 'Conversation'}</strong><p>Invited by {invitation.From}</p></div>
                <Button variant="quiet" disabled={busy} onClick={() => void run(async () => {
                  await write('thread/invite/accept', { ID: invitation.ID }); route(invitation.ThreadID);
                })}>Join conversation</Button>
              </li>)}</ul>
            </section>}
            <ConversationIndex threads={threads} tasks={tasks.filter((task) => !task.PrivateMemberID)} role={workspace.Role} open={route} />
          </>}
        </section>}
        {view === 'tasks' && <section className="page"><TaskBoard tasks={tasks} assignees={assignees} busy={busy}
          notice={notice} clearNotice={() => setNotice('')} update={updateTask} manageSchedule={(action, task) => {
          if (action === 'edit' || action === 'cancel') {
            setNotice('');
            setSchedule(task);
            setModal(action === 'edit' ? 'edit-schedule' : 'cancel-schedule');
          } else {
            void changeSchedule(action, task);
          }
        }} /></section>}
        {view === 'reminders' && <section className="page"><ReminderCalendar selected={selectedDay} reminders={workspace.Reminders ?? []}
          select={setSelectedDay} add={() => setModal('reminder')}
          complete={(id) => void run(async () => { await write('reminder/done', { ID: id }); })} /></section>}
        {view === 'drive' && <SharedDrive owner={state.admin} />}
        {settingsRestricted && <div className="page"><p className="panel p-4">Workspace administrator access is required.</p></div>}
        {view === 'activity' && state.admin && <div className="page">
          {isOwner && state.managedConnections ? <ConnectionActivity /> : <p className="panel p-4">
            {state.managedConnections ? 'The workspace owner can view activity for their connected accounts.' : 'Activity is available when managed Agent Connections are enabled.'}
          </p>}
        </div>}
        {view === 'settings' && state.admin && <section className="page"><Settings theme={theme} members={state.directory} owner={state.admin}
          viewerId={state.viewerId} teamInvites={state.teamInvites ?? []}
          createInvite={async (Email, Role) => {
            let created: TeamInvitationResult | undefined;
            await run(async () => {
              const result = await api<TeamInvitationResult>('team/invite', { Email, Role });
              created = result;
              const { invites } = result;
              setState((current) => current && { ...current, teamInvites: invites });
            });
            return created;
          }}
          revokeInvite={(ID) => run(async () => {
            const { invites } = await api<{ invites: TeamInvitation[] }>('team/invite/revoke', { ID });
            setState((current) => current && { ...current, teamInvites: invites });
          })}
          changeRole={(ID, Role) => void run(async () => {
            await write('team/role', { ID, Role });
            setNotice('Team role updated.');
          })}
          agentMemories={state.agentMemories ?? {}}
          saveAgentMemory={(memory, onError) => run(async () => { await write('agent/memory', memory); }, onError)}
          agents={workspaceAgents} busy={busy} addAgent={(settings, onError) => run(async () => { await write('agent/add', settings); }, onError)}
          updateAgent={(settings, onError) => run(async () => { await write('agent/update', settings); }, onError)}
          removeAgent={(id, onError) => run(async () => { await write('agent/remove', { ID: id }); }, onError)}
          channels={workspace.Channels ?? {}} changeTheme={changeTheme}
          managedConnections={state.managedConnections && isOwner ? { agents: managedAgents, grants, busy, saveGrants } : undefined}
          agentConnection={{ enabled: Boolean(workspace.AgentConnectionEnabled), hasKey: Boolean(state.agentConnectionHasKey) }}
          saveAgentConnection={(settings) => run(async () => {
            await write('agent-connection', settings);
            setNotice('Agent Connection settings saved.');
          })}
          gitTokenStatus={state.gitTokenStatus ?? {}}
          saveGitToken={(settings) => run(async () => {
            await write('git-token', settings);
            setNotice(settings.Remove ? 'Git token removed.' : 'Git token saved.');
          })}
          saveChannel={(channel, destination, button) => {
            button.disabled = true;
            void run(async () => {
              await write('integration', { Channel: channel, Destination: destination });
              setNotice(channel + ' destination saved.');
            }).finally(() => { button.disabled = false; });
          }} /></section>}
      </section>}

      {modal === 'invite' && <Modal title="Invite people" close={close}>
        <div className="segmented mb-4" role="group" aria-label="Invitation type">
          <button aria-pressed={inviteMode === 'email'} onClick={() => { setInviteMode('email'); setNotice(''); }}>By email</button>
          <button aria-pressed={inviteMode === 'teammate'} onClick={() => { setInviteMode('teammate'); setNotice(''); }}>Workspace teammate</button>
        </div>
        {inviteMode === 'email' && <form className="stack" onSubmit={(event) => {
          const data = dataOf(event);
          void run(async () => {
            const result = await api<{ email: string }>('thread/invite/email', { ...data, ThreadID: current?.ID });
            close();
            setNotice('Invitation emailed to ' + result.email + '.');
          });
        }}>
          <p>Email a single-use invitation. Your guest can join this conversation without creating an account.</p>
          <label>Email address<Input name="Email" type="email" required maxLength={254} /></label>
          <Button type="submit" disabled={busy}>{busy ? 'Sending…' : 'Send invitation email'}</Button>
        </form>}
        {inviteMode === 'teammate' && (teammates.length ? <form className="stack" onSubmit={(event) => {
          const data = dataOf(event);
          void run(async () => { await write('thread/invite', { ...data, ThreadID: current?.ID }); close(); setNotice('Conversation invitation sent.'); });
        }}>
          <label>Workspace teammate<Select name="MemberID">
            {teammates.map((person) => <option key={person.ID} value={person.ID}>{person.Name} ({person.Email})</option>)}
          </Select></label>
          <Button type="submit" disabled={busy}>Send invitation</Button>
        </form> : <p>There are no other members in this workspace.</p>)}
        {notice && <p className="mt-3" role="status">{notice}</p>}
      </Modal>}

      {modal === 'task' && <Modal title="New task" close={close}>
        <NewTaskForm assignees={assignees} busy={busy} notice={notice} submit={(path, data) => {
          void run(async () => { await write(path, data); close(); });
        }} />
      </Modal>}

      {modal === 'edit-schedule' && schedule && <Modal title="Edit schedule" close={close}>
        <form className="stack" onSubmit={(event) => {
          const data = dataOf(event);
          void changeSchedule('edit', schedule, { ...data, LocalDue: data.LocalDue === scheduleDue ? undefined : data.LocalDue });
        }}>
          <label>Task title<Input name="Title" required maxLength={120} defaultValue={schedule.Title} /></label>
          <label>Task brief<Textarea name="Brief" required maxLength={6000} rows={5} defaultValue={schedule.Brief} /></label>
          <label>Frequency<Select name="Recurrence" defaultValue={schedule.Recurrence ?? ''}>
            {!schedule.Recurrence && <option value="">Once</option>}
            <option value="daily">Daily</option><option value="weekly">Weekly</option>
          </Select></label>
          <label>Next run ({schedule.ScheduledTimeZone || 'UTC'})<Input name="LocalDue" type="datetime-local" required defaultValue={scheduleDue} /></label>
          <Button type="submit" disabled={busy}>Save schedule</Button>
        </form>
        {notice && <p className="mt-3" role="status">{notice}</p>}
      </Modal>}

      {modal === 'cancel-schedule' && schedule && <Modal title="Cancel schedule" close={close}>
        <div className="stack">
          <p>Cancel {schedule.Recurrence ? 'future runs' : 'the scheduled run'} of <strong>{schedule.Title}</strong>?</p>
          <div className="flex flex-wrap gap-2">
            <Button type="button" variant="quiet" onClick={close} disabled={busy}>Keep schedule</Button>
            <Button type="button" onClick={() => void changeSchedule('cancel', schedule)} disabled={busy}>Cancel schedule</Button>
          </div>
          {notice && <p role="status">{notice}</p>}
        </div>
      </Modal>}

      {modal === 'reminder' && <Modal title="Add a reminder" close={close}><form className="stack" onSubmit={(event) => {
        const data = dataOf(event);
        const due = new Date(String(data.Due));
        void run(async () => { await write('reminder', { Text: data.Text, Due: due.toISOString() }); setSelectedDay(due); close(); });
      }}>
        <label>Reminder<Input name="Text" required maxLength={4000} /></label>
        <label>Due<Input name="Due" type="datetime-local" defaultValue={localDay(selectedDay) + 'T09:00'} required /></label>
        <Button type="submit" disabled={busy}>Add reminder</Button>
      </form>{notice && <p role="status">{notice}</p>}</Modal>}
    </main>
  </WorkspaceShell>;
}
