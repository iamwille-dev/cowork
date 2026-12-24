'use client';

import {
  CopilotChatView, CopilotKitProvider, type CopilotChatAssistantMessage, type CopilotChatUserMessage,
  type Message as CopilotMessage,
} from '@copilotkit/react-core/v2';
import { useChat } from '@chat-adapter/web/react';
import { ClipboardDocumentListIcon, ClockIcon, SparklesIcon } from '@heroicons/react/24/outline';
import { createContext, useContext, useId, useRef, useState, type ComponentProps } from 'react';
import { Button } from './app/components/button';
import { fieldClassName } from './app/components/input';
import { CopyReply, ReplyMarkdown } from './app/components/reply-markdown';
import { ConversationTaskReview, type Task, type TaskReviewDecision } from './app/components/tasks';
import type { Message } from './conversations';

export type ActionApproval = {
  ID: string; Status: string; Repository?: string; Title?: string; Body?: string;
  ConnectionLabel?: string; IssueURL?: string; Failure?: string; Tool?: string; Scope?: string;
  Args?: Record<string, unknown>; Decision?: ActionDecision;
};
export type ActionDecision = 'always' | 'once' | 'decline';

type ConversationProps = {
  role: string;
  agentName?: string;
  viewer: string;
  threadId: string;
  guest?: boolean;
  readOnly?: boolean;
  readOnlyMessage?: string;
  channel?: 'Slack' | 'Telegram';
  busy?: boolean;
  messages: Message[];
  tasks?: Task[];
  approvals?: ActionApproval[];
  decideApproval?: (approval: ActionApproval, decision: ActionDecision) => Promise<void>;
  reviewTask?: (task: Task, decision: TaskReviewDecision, feedback?: string) => Promise<void>;
  send: (transport: () => Promise<void>) => Promise<void>;
};

type ConversationMeta = Pick<ConversationProps, 'busy' | 'decideApproval'> & {
  messages: Map<string, Message>;
  approvals: Map<string, ActionApproval>;
};
const ConversationContext = createContext<ConversationMeta | null>(null);

function AgentMark({ className = '' }: { className?: string }) {
  return <span className={`chat-agent-mark ${className}`} aria-hidden="true"><SparklesIcon /></span>;
}

function ToolApproval({ approval, busy, decide }: {
  approval: ActionApproval; busy?: boolean;
  decide?: (approval: ActionApproval, decision: ActionDecision) => Promise<void>;
}) {
  const label = useId();
  const [sending, setSending] = useState<ActionDecision>();
  const [error, setError] = useState('');
  const pending = approval.Status === 'Pending';
  const showActions = pending && decide;
  const { Args: args, Scope: scope, Tool: tool } = approval;
  const github = tool === 'github_create_issue' || Boolean(approval.Repository);
  const toolName = tool?.replace(/^mastra_/, '').replace(/([a-z])([A-Z])/g, '$1 $2').replace(/[_-]/g, ' ').toLowerCase();
  const heading = github ? 'Create GitHub issue' : toolName ? toolName[0].toUpperCase() + toolName.slice(1) : 'Tool approval';
  const repository = approval.Repository || (typeof args?.owner === 'string' && typeof args?.repo === 'string' ? `${args.owner}/${args.repo}` : '');
  const title = approval.Title || (typeof args?.title === 'string' ? args.title : '');
  const draft = typeof args?.body === 'string' ? args.body : approval.Body;
  const connection = approval.ConnectionLabel || (typeof args?.connection_id === 'string' ? args.connection_id : '');
  const grantScope = scope?.startsWith('arguments:') ? 'this exact request' : scope?.startsWith('connection:')
    ? 'this tool and connected account' : 'this tool';
  async function submit(decision: ActionDecision) {
    if (!decide || sending || busy) return;
    setSending(decision);
    setError('');
    try { await decide(approval, decision); }
    catch (failure) { setError((failure as Error).message); }
    finally { setSending(undefined); }
  }
  return <section className="chat-approval panel" aria-labelledby={label}>
    <div className="chat-approval-heading">
      <h3 id={label}>{heading}</h3>
      <span role="status" className={'status ' + (pending ? 'attention' : approval.Status === 'Approved' ? 'review' : 'open')}>
        {pending ? 'Approval required' : approval.Status === 'Running' ? 'Resuming…'
          : approval.Status === 'Approved' && approval.Decision === 'always' ? 'Always approved' : approval.Status}
      </span>
    </div>
    {github && repository ? <>
      <p className="chat-approval-target">{repository}{connection && <> · {connection}</>}</p>
      <strong>{title}</strong>
      {draft && <div className="chat-approval-draft" tabIndex={0} aria-label="Proposed issue body">{draft}</div>}
    </> : args && Object.keys(args).length > 0 &&
      <pre className="chat-approval-draft" tabIndex={0} aria-label="Tool inputs">{JSON.stringify(args, null, 2)}</pre>}
    {approval.Failure && <p className="task-error">{approval.Failure}</p>}
    {approval.Status === 'Outcome unknown' && <p>Check the outcome before running this tool again.</p>}
    {approval.IssueURL && <a href={approval.IssueURL} target="_blank" rel="noopener">Open issue in GitHub</a>}
    {showActions && <>
      <p className="chat-approval-target">Always approve applies to {grantScope} for you in this workspace.</p>
      <div className="chat-approval-actions">
        <Button disabled={busy || Boolean(sending)} onClick={() => void submit('once')}>{sending === 'once' ? 'Approving…' : 'Approve once'}</Button>
        <Button variant="quiet" disabled={busy || Boolean(sending)} onClick={() => void submit('always')}>{sending === 'always' ? 'Saving…' : 'Always approve'}</Button>
        <Button variant="quiet" disabled={busy || Boolean(sending)} onClick={() => void submit('decline')}>Decline</Button>
      </div>
    </>}
    {error && <p className="task-error" role="alert">{error}</p>}
  </section>;
}

function ConversationMessage({ message }: { message: { id: string; role: 'assistant' | 'user' } }) {
  const context = useContext(ConversationContext);
  const record = context?.messages.get(message.id);
  const body = useRef<HTMLDivElement>(null);
  if (!record) return null;
  const createdAt = new Date(record.At);
  const date = Number.isNaN(createdAt.valueOf()) ? undefined : createdAt.toLocaleString([], { dateStyle: 'medium', timeStyle: 'short' });
  const agent = message.role === 'assistant';
  return <article className={agent ? 'chat-turn chat-turn-agent' : 'chat-turn chat-turn-user'}>
    {agent && <AgentMark />}
    <div className="chat-turn-content">
      <div className="chat-byline">
        <strong>{record.Author}</strong>
        {record.Origin === 'slack' && <span>Slack</span>}
        {record.Origin === 'web' && <span>Cowork</span>}
        {date && <time dateTime={record.At}>{date}</time>}
      </div>
      {record.TurnState === 'failed' && <p role="status" className="text-sm text-[var(--muted)]">Agent turn could not be completed.</p>}
      {record.SlackDelivery && record.SlackDelivery !== 'confirmed' && <p role="status" className="text-sm text-[var(--muted)]">Slack delivery {record.SlackDelivery}</p>}
      <div ref={body} className="message-body">
        {agent ? <ReplyMarkdown text={record.Text} /> : record.Text}
      </div>
      {agent && record.Text.trim() && <CopyReply text={record.Text} body={body} />}
      {record.ApprovalIDs?.map((id) => {
        const approval = context?.approvals.get(id);
        return approval ? <ToolApproval key={id} approval={approval} busy={context?.busy} decide={context?.decideApproval} /> : null;
      })}
    </div>
  </article>;
}

const taskPrompts: Record<string, string> = {
  Developer: 'Create a task to build a launch page.',
  'Product Manager': 'Create a task to draft a launch brief.',
  'Sales Lead': 'Create a task to draft a prospect follow-up.',
  'Social Media': 'Create a task to plan next week’s posts.',
};

function ConversationStart({ role, select }: { role: string; select: (prompt: string) => void }) {
  return <div className="chat-empty">
    <AgentMark className="chat-agent-mark-large" />
    <h2>What are we working on?</h2>
    <p>Start with a question, a task, or something to remember.</p>
    <div className="chat-suggestions">
      <button type="button" onClick={() => select(taskPrompts[role] ?? 'Create a task to plan the launch.')}>
        <ClipboardDocumentListIcon aria-hidden="true" /> Draft a task
      </button>
      <button type="button" onClick={() => select('Remind me to review the launch tomorrow at 10 am.')}>
        <ClockIcon aria-hidden="true" /> Set a reminder
      </button>
    </div>
  </div>;
}

function SendButton(props: ComponentProps<'button'>) {
  return <Button {...props} className="chat-send" aria-label="Send message">Send</Button>;
}

function LatestMessages(props: ComponentProps<'button'>) {
  return <button {...props} type="button" className="chat-latest">Latest messages</button>;
}

export function Conversation({
  role, agentName, viewer, threadId, guest, readOnly, readOnlyMessage, channel, busy, messages, tasks = [],
  approvals = [], decideApproval, reviewTask, send,
}: ConversationProps) {
  const [pending, setPending] = useState<{ message: Message; before: number } | null>(null);
  const [draft, setDraft] = useState('');
  const submitting = useRef(false);
  const composer = useRef<HTMLDivElement>(null);
  const error = useRef<Error | undefined>(undefined);
  const chat = useChat({ api: '/api/web-chat', onError: (failure) => { error.current = failure; } });
  const displayed = pending && messages.length === pending.before ? [...messages, pending.message] : messages;
  const records = new Map<string, Message>();
  const transcript: CopilotMessage[] = displayed.map((message, index) => {
    const id = message.ID ?? message.At + '-' + index;
    records.set(id, message);
    return {
      id,
      role: message.Agent || (!message.SenderID && message.Author === role + ' agent') ? 'assistant' : 'user',
      content: message.Text,
    };
  });

  async function submit(text: string) {
    if (readOnly || busy || submitting.current || !text.trim()) return;
    submitting.current = true;
    setPending({ before: messages.length, message: { Author: viewer, Text: text, At: new Date().toISOString(), SenderID: 'pending' } });
    try {
      await send(async () => {
        error.current = undefined;
        try {
          await chat.sendMessage({ text }, {
            headers: {
              'X-Cowork-Time-Zone': Intl.DateTimeFormat().resolvedOptions().timeZone,
              'X-Cowork-Thread': threadId,
              ...(guest && { 'X-Cowork-Guest': '1' }),
            },
          });
          if (error.current) throw error.current;
        } finally {
          chat.setMessages([]);
        }
      });
    } finally {
      submitting.current = false;
      setPending(null);
    }
  }

  return <CopilotKitProvider runtimeUrl="/api/copilotkit" enableInspector={false} showIntelligenceIndicator={false}>
    <ConversationContext.Provider value={{ messages: records, approvals: new Map(approvals.map((approval) => [approval.ID, approval])),
      busy, decideApproval }}>
      <CopilotChatView
        messages={transcript}
        welcomeScreen={false}
        inputValue={draft}
        onInputChange={setDraft}
        isRunning={Boolean(pending)}
        onSubmitMessage={busy || pending || readOnly ? undefined : (text) => { void submit(text); }}
        input={{
          textArea: { className: fieldClassName(), 'aria-label': 'Message', placeholder: 'Message your agent…', rows: 1, maxLength: 4000 },
          sendButton: SendButton,
          children: ({ textArea, sendButton }) => <div className="chat-composer">{textArea}{sendButton}</div>,
        }}
        scrollView={{ className: 'conversation-viewport', 'aria-label': 'Conversation history', scrollToBottomButton: LatestMessages }}
        messageView={{
          // The slot types include static members of the default components.
          assistantMessage: ConversationMessage as typeof CopilotChatAssistantMessage,
          userMessage: ConversationMessage as unknown as typeof CopilotChatUserMessage,
          messageFeedback: false,
          children: ({ messageElements }) => <>
            {!readOnly && !transcript.length && <ConversationStart role={role} select={(text) => {
              setDraft(text);
              composer.current?.querySelector('textarea')?.focus();
            }} />}
            <div className="chat-transcript" role="log" aria-label="Messages">
              {messageElements}
              {pending && <div className="chat-thinking" role="status">
                <AgentMark />
                <span className="chat-activity" aria-hidden="true"><i /><i /><i /></span>
                <span className="sr-only">Waiting for {agentName ?? `the ${role} agent`}</span>
              </div>}
            </div>
            {!guest && <ConversationTaskReview tasks={tasks} review={reviewTask} busy={busy} />}
          </>,
        }}>
        {({ scrollView, input }) => <div className="conversation-shell">
          <div className="chat-scroll">{scrollView}</div>
          <div className="chat-dock" ref={composer}>
            {readOnly ? <p className="px-4 py-2 text-sm">{readOnlyMessage ?? `Reply in ${channel ?? 'the linked channel'}.`}</p> : input}
          </div>
        </div>}
      </CopilotChatView>
    </ConversationContext.Provider>
  </CopilotKitProvider>;
}
