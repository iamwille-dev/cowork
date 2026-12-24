import { createTool } from '@mastra/core/tools';
import { z } from 'zod';
import { taskStatuses } from '../../task-status.ts';
import { taskPreviewUrl } from '../task-preview.ts';
import { reportScheduledTask, scheduledTaskBlocker } from '../workflows/background-task.ts';

type RecordResult = { id: string; status?: string; due?: string; error?: string; previewUrl?: string };
export type WorkspaceWrite = (route: 'task' | 'task/schedule' | 'task/schedule/update' | 'task/update' | 'reminder', data: Record<string, unknown>) => Promise<RecordResult>;
const taskMatch = z.object({
  ID: z.string(), Title: z.string(), Status: z.string(), Author: z.string(), PreviewURL: z.string().optional(),
  Review: z.object({ Decision: z.enum(['approve', 'changes']), By: z.string(), Feedback: z.string(), At: z.string() }).optional(),
});
type TaskMatch = z.infer<typeof taskMatch>;
export type WorkspaceFindTasks = (query: string) => Promise<{ tasks?: TaskMatch[]; more?: boolean; error?: string }>;

const outcome = z.object({
  id: z.string().optional(),
  status: z.string().optional(),
  due: z.string().optional(),
  error: z.string().optional(),
  previewUrl: z.string().optional(),
});
const unavailable = { error: 'Creating workspace items requires a signed-in Cowork conversation.' };
const boardUnavailable = { error: 'The task board requires a signed-in Cowork conversation.' };
const scheduleTimeZone = z.string().trim().min(1).max(100).optional().describe(
  'IANA time zone specified by the participant, such as America/Regina. It determines the local hour of recurring runs.',
);
const scheduledDate = z.object({
  due: z.iso.datetime({ offset: true }).describe('First future run as an RFC 3339 timestamp with the requested local UTC offset'),
  recurrence: z.enum(['daily', 'weekly']).optional().describe('Omit for a one-time run. Weekly repeats on the weekday of the first run.'),
});
export const gmailDigestScheduleInstructions = 'For an explicitly requested scheduled email digest, use list_connections and scheduleGmailDigest for unread Gmail. Choose the only matching Gmail account with both gmail_search and gmail_read if there is one. Ask only for missing or ambiguous schedule details or account selection. When the details are available, save the schedule in this turn without asking for confirmation. Use the participant’s explicitly requested time zone ahead of their profile or conversation time zone. Interpret Eastern time as America/New_York. Read no emails during setup. The digest appears privately in Cowork Tasks.';
export const gmailDigestScheduleUnavailable = 'For a scheduled email digest, explain the specific setup requirement. Keep the digest private. Do not use a generic task or reminder to replace it.';

export const findTasks = createTool({
  id: 'findTasks',
  description: 'Find tasks in the current workspace by title or exact ID. Results include status, review feedback, and any sandbox preview URL. Use this to identify one task before updating it. Pass an empty query to list recent tasks.',
  inputSchema: z.object({ query: z.string().trim().max(120) }),
  outputSchema: z.object({
    tasks: z.array(taskMatch).optional(),
    more: z.boolean().optional(),
    error: z.string().optional(),
  }),
  execute: async ({ query }, context) => {
    const find = context?.requestContext?.get('workspaceFindTasks');
    if (typeof find !== 'function') return boardUnavailable;
    const result = await (find as WorkspaceFindTasks)(query);
    if (!result.tasks) return result;
    return { ...result, tasks: result.tasks.map(({ PreviewURL, ...task }) => {
      const url = taskPreviewUrl(task, PreviewURL);
      return url ? { ...task, PreviewURL: url } : task;
    }) };
  },
});

export const updateTask = createTool({
  id: 'updateTask',
  description: 'Edit a Cowork task’s title or brief, or move it to a board column. Only call on explicit participant request after finding one matching task with findTasks. Assigned means Planned and Completed means Done.',
  inputSchema: z.object({
    id: z.string().min(1),
    expectedStatus: z.string().min(1).describe('The current status returned by findTasks'),
    status: z.enum(taskStatuses).optional(),
    title: z.string().trim().min(1).max(120).optional(),
    brief: z.string().trim().min(1).max(6000).optional(),
  }),
  outputSchema: outcome,
  execute: async (input, context) => {
    if (input.expectedStatus === 'Ready for review' && input.status && input.status !== 'Ready for review') {
      return { error: 'A person must review this task using its approval controls in Cowork.' };
    }
    const write = context?.requestContext?.get('workspaceWrite');
    if (typeof write !== 'function') return boardUnavailable;
    return (write as WorkspaceWrite)('task/update', {
      ID: input.id, ExpectedStatus: input.expectedStatus, Status: input.status, Title: input.title, Brief: input.brief,
    });
  },
});

export const createTask = createTool({
  id: 'createTask',
  description: 'Assign work on the Cowork task board when the participant asks for an assignment. Use background execution for a written deliverable or Workspace Drive work, and implementation for Developer sandbox work.',
  inputSchema: z.object({
    title: z.string().trim().min(1).max(120),
    brief: z.string().trim().min(1).max(6000),
    repository: z.url({ protocol: /^https$/ }).max(500).optional().describe('Repository URL explicitly supplied by the user'),
    changesUI: z.boolean().describe('Whether the task changes a user interface and needs a screenshot'),
    execution: z.enum(['background', 'implementation']).optional().describe('Use background for general work, including when the active agent is Developer. Use implementation for software changes.'),
  }),
  outputSchema: outcome,
  execute: async (input, context) => {
    const write = context?.requestContext?.get('workspaceWrite');
    if (typeof write !== 'function') return unavailable;
    return (write as WorkspaceWrite)('task', {
      Title: input.title, Brief: input.brief, Repository: input.repository, UI: input.changesUI,
      ...(input.execution === 'background' && { Background: true }),
    });
  },
});

export const createReminder = createTool({
  id: 'createReminder',
  description: 'Save a reminder with the explicitly requested date and time in the current Cowork workspace.',
  inputSchema: z.object({
    text: z.string().trim().min(1).max(4000),
    due: z.iso.datetime({ offset: true }).describe('Future RFC 3339 timestamp including seconds and the UTC offset for the requested local time'),
  }),
  outputSchema: outcome,
  execute: async (input, context) => {
    if (Date.parse(input.due) <= Date.now()) return { error: 'Choose a future date and time.' };
    const write = context?.requestContext?.get('workspaceWrite');
    if (typeof write !== 'function') return unavailable;
    return (write as WorkspaceWrite)('reminder', { Text: input.text, Due: input.due });
  },
});

export const scheduleTask = createTool({
  id: 'scheduleTask',
  description: 'Schedule work once, daily, or weekly. For Developer implementation, identify any UI changes and the repository if supplied. Private email digests require scheduleGmailDigest.',
  inputSchema: z.object({
    title: z.string().trim().min(1).max(120),
    brief: z.string().trim().min(1).max(6000).describe('The full task and any user-provided material needed to perform it later'),
    repository: z.url({ protocol: /^https$/ }).max(500).optional().describe('Repository URL explicitly supplied by the user'),
    changesUI: z.boolean().optional().describe('Whether the task implements UI changes and needs a screenshot and sandbox preview'),
    timeZone: scheduleTimeZone,
    when: z.union([
      scheduledDate,
      z.object({ delaySeconds: z.number().int().min(1).max(31_536_000).describe('Number of seconds from scheduling until the agent should run') }),
    ]),
  }),
  outputSchema: outcome,
  execute: async (input, context) => {
    const write = context?.requestContext?.get('workspaceWrite');
    if (typeof write !== 'function') return unavailable;
    if (!input.changesUI && !input.repository) {
      const error = await scheduledTaskBlocker(context?.requestContext, { Title: input.title, Brief: input.brief });
      if (error) {
        reportScheduledTask(context?.requestContext, error);
        return { error };
      }
    }
    return (write as WorkspaceWrite)('task/schedule', {
      Title: input.title, Brief: input.brief,
      Repository: input.repository, UI: input.changesUI,
      ...(input.timeZone && { TimeZone: input.timeZone }),
      ...('due' in input.when ? { Due: input.when.due, Recurrence: input.when.recurrence } : { DelaySeconds: input.when.delaySeconds }),
    });
  },
});

export const manageSchedule = createTool({
  id: 'manageSchedule',
  description: 'Edit, pause, resume, or cancel an existing Cowork schedule on explicit request. Use findTasks to identify the unique schedule first. Keep schedule fields the participant does not ask to change.',
  inputSchema: z.object({
    id: z.string().min(1).describe('The schedule ID returned by findTasks'),
    action: z.enum(['pause', 'resume', 'cancel', 'edit']),
    title: z.string().trim().min(1).max(120).optional(),
    brief: z.string().trim().min(1).max(6000).optional(),
    recurrence: z.enum(['once', 'daily', 'weekly']).optional(),
    localDue: z.string().regex(/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/).optional()
      .describe('New next run as YYYY-MM-DDTHH:mm in the existing schedule time zone'),
  }),
  outputSchema: outcome,
  execute: async ({ id, action, title, brief, recurrence, localDue }, context) => {
    const write = context?.requestContext?.get('workspaceWrite');
    if (typeof write !== 'function') return boardUnavailable;
    return (write as WorkspaceWrite)('task/schedule/update', {
      ID: id, Action: action, Title: title, Brief: brief, Recurrence: recurrence === 'once' ? '' : recurrence, LocalDue: localDue,
    });
  },
});

export const scheduleGmailDigest = createTool({
  id: 'scheduleGmailDigest',
  description: 'Schedule a private digest of unread Gmail inbox messages once, daily, or weekly. Use only when the participant explicitly requests the schedule. Get the Gmail connection ID from list_connections. Ask which account to use if more than one Gmail account matches.',
  inputSchema: z.object({
    connectionId: z.string().min(1).max(80).describe('Gmail connection ID selected from list_connections'),
    localDue: z.iso.datetime({ local: true, precision: -1 }).regex(/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/)
      .describe('First future run in the requested time zone as YYYY-MM-DDTHH:mm, without a UTC offset or Z. Preserve the requested local clock time.'),
    timeZone: scheduleTimeZone.unwrap().describe('IANA time zone for the requested clock time. Use America/New_York for Eastern time.'),
    recurrence: scheduledDate.shape.recurrence,
  }),
  outputSchema: outcome,
  execute: async ({ connectionId, localDue, recurrence, timeZone }, context) => {
    const write = context?.requestContext?.get('workspaceWrite');
    if (typeof write !== 'function') return unavailable;
    return (write as WorkspaceWrite)('task/schedule', {
      Title: 'Unread Gmail digest', Brief: 'Summarize unread inbox messages, highlight actions, and flag any deadlines.',
      GmailConnectionID: connectionId, LocalDue: localDue, Recurrence: recurrence, TimeZone: timeZone,
    });
  },
});

export const getCurrentDate = createTool({
  id: 'getCurrentDate',
  description: 'Get the current date and time.',
  outputSchema: z.object({
    currentDate: z.string().optional(),
    longDate: z.string().optional(),
  }),
  execute: async () => {
    const now = new Date();

    return {
      currentDate: now.toISOString(),
      longDate: new Intl.DateTimeFormat('en-US', {
        weekday: 'long',
        year: 'numeric',
        month: 'long',
        day: 'numeric',
      }).format(now),
    };
  },
});
