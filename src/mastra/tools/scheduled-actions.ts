import { createHash, randomUUID } from 'node:crypto';
import type { Mastra } from '@mastra/core';
import type { RequestContext } from '@mastra/core/request-context';
import { createTool } from '@mastra/core/tools';
import { z } from 'zod';
import type { ChannelActor } from '../channels/tools.ts';
import { reportScheduledTask, scheduledTaskBlocker } from '../workflows/background-task.ts';

export const scheduledActionWorkflowId = 'cowork-scheduled-action';

const action = z.discriminatedUnion('kind', [
  z.object({ kind: z.literal('message'), text: z.string().trim().min(1).max(4000) }),
  z.object({
    kind: z.literal('task'),
    title: z.string().trim().min(1).max(120),
    brief: z.string().trim().min(1).max(6000),
    repository: z.url({ protocol: /^https$/ }).max(500).optional(),
    changesUI: z.boolean().optional(),
  }),
]);
const timing = z.union([
  z.object({ everyMinutes: z.number().int().min(1).max(60).describe('A minute interval that divides 60, such as 5, 10, 15, 20, or 30') }),
  z.object({ cron: z.string().trim().min(1).max(100).describe('Standard five-field cron expression for a recurring local time') }),
  z.object({ due: z.iso.datetime({ offset: true }).describe('One future occurrence as an RFC 3339 timestamp') }),
  z.object({ delaySeconds: z.number().int().min(1).max(31_536_000).describe('Delay in seconds before a one-time occurrence') }),
]);
const inputSchema = z.object({
  action,
  when: timing,
  timeZone: z.string().trim().min(1).max(100).optional().describe('Explicitly requested IANA time zone, otherwise use the conversation time zone'),
});

export const scheduledActionInstructions = [
  'Use scheduleAction when the participant explicitly asks for a recurring reminder or a message delivered in this conversation at a later time.',
  'For “remind me every 5 mins”, schedule a message with everyMinutes 5. When no reminder subject was given or discussed, use “Reminder.” without asking a follow-up.',
  'Use scheduleAction with kind task for work on a minute or cron cadence. The brief must be self-contained and describe one occurrence, including the required source, freshness and deliverable. Keep the cadence in when. Use scheduleTask for one-time, daily, and weekly task board schedules and scheduleGmailDigest for private Gmail digests.',
  'When only recurring work is requested, check whether the schedule can run before trying to perform any work in chat. Use no shell or one-off lookup to substitute for a recurring source. If scheduling or a required capability is unavailable, report the blocker. Do not create an immediate task, a one-time task, or a reminder as a fallback.',
  'Use createReminder for a one-time calendar entry unless the participant requests a message or notification in this conversation.',
  'When asked to list, pause, resume, or cancel scheduled messages or Mastra tasks, use listScheduledActions and identify a unique match before calling manageScheduledAction.',
  'Confirm a schedule only when the tool returns its ID, and report the next occurrence and its time zone if available.',
].join(' ');

type ScheduleBinding = {
  schedules: Mastra['schedules'];
  workspace: string;
  scope: string[];
  timeZone: string;
  authorize: (input: Record<string, unknown>) => Promise<Response>;
  slack?: Pick<ChannelActor, 'Agent' | 'Installation' | 'WorkspaceID' | 'SenderID' | 'Conversation'>;
};

function scheduleTiming(when: z.infer<typeof timing>, timeZone: string) {
  if ('delaySeconds' in when) return { runAt: Date.now() + when.delaySeconds * 1000 };
  if ('due' in when) {
    const runAt = Date.parse(when.due);
    if (runAt <= Date.now()) throw new Error('Choose a future time.');
    return { runAt };
  }
  if ('cron' in when) {
    if (!/^[\d*,/\-]+(?: +[\d*,/\-]+){4}$/.test(when.cron)) {
      throw new Error('Use a five-field numeric cron expression.');
    }
    return { cron: when.cron };
  }
  const { everyMinutes } = when;
  if (60 % everyMinutes !== 0) throw new Error('Choose a minute interval that divides an hour, such as 5, 10, or 15 minutes.');
  const [minute, second] = new Intl.DateTimeFormat('en-GB', {
    timeZone, minute: '2-digit', second: '2-digit',
  }).format(new Date()).split(':').map(Number);
  const offset = minute % everyMinutes;
  return { cron: `${second} ${offset}-59/${everyMinutes} * * * *` };
}

function scopeId(binding: ScheduleBinding) {
  return createHash('sha256').update(JSON.stringify([binding.workspace, ...binding.scope])).digest('hex');
}

const scheduleViewSchema = z.object({
  id: z.string(),
  status: z.string(),
  title: z.string().optional(),
  cadence: z.string().optional(),
  timeZone: z.string().optional(),
  nextRun: z.string().optional(),
});
const scheduleError = z.object({ error: z.string() });
const scheduleResult = z.union([scheduleViewSchema, scheduleError]);

function scheduleView(schedule: {
  id: string; status: string; nextFireAt: number; timezone?: string; metadata?: Record<string, unknown>;
}) {
  return {
    id: schedule.id,
    status: schedule.status,
    title: typeof schedule.metadata?.title === 'string' ? schedule.metadata.title : undefined,
    cadence: typeof schedule.metadata?.cadence === 'string' ? schedule.metadata.cadence : undefined,
    timeZone: schedule.timezone,
    ...(schedule.status === 'active' && { nextRun: new Date(schedule.nextFireAt).toISOString() }),
  };
}

function bindingFor(context?: RequestContext) {
  return context?.getRaw('conversationSchedule') as ScheduleBinding | undefined;
}

function ownsSchedule(binding: ScheduleBinding, schedule: {
  workflowId?: string; resourceId?: string; metadata?: Record<string, unknown>;
}) {
  return schedule.workflowId === scheduledActionWorkflowId && schedule.resourceId === binding.workspace &&
    schedule.metadata?.scope === scopeId(binding);
}

const unavailable = { error: 'Scheduled conversation actions require a signed-in Cowork conversation or connected messaging channel.' };

async function saveSchedule({ action, when, timeZone }: z.infer<typeof inputSchema>, requestContext?: RequestContext) {
  const binding = bindingFor(requestContext);
  if (!binding) return unavailable;
  const zone = timeZone ?? binding.timeZone;
  let schedule: ReturnType<typeof scheduleTiming>;
  try {
    new Intl.DateTimeFormat('en', { timeZone: zone });
    schedule = scheduleTiming(when, zone);
  } catch (error) {
    return { error: error instanceof RangeError ? 'Choose a valid IANA time zone.' : (error as Error).message };
  }
  if (action.kind === 'task' && !action.changesUI && !action.repository) {
    const error = await scheduledTaskBlocker(requestContext, { Title: action.title, Brief: action.brief });
    if (error) return { error };
  }
  const id = `schedule_cowork-${binding.workspace}-${randomUUID()}`;
  try {
    const authorization = await binding.authorize(action.kind === 'message'
      ? { ID: id, Kind: action.kind, Text: action.text }
      : { ID: id, Kind: action.kind, Title: action.title, Brief: action.brief, Repository: action.repository, ChangesUI: action.changesUI, TimeZone: zone });
    if (!authorization.ok) {
      const detail = await authorization.json().catch(() => ({})) as { error?: string };
      return { error: detail.error ?? 'Cowork could not authorize this schedule.' };
    }
    const { token } = await authorization.json() as { token?: string };
    if (!token) return { error: 'Cowork could not authorize this schedule.' };
    const created = await binding.schedules.create({
      id, workflowId: scheduledActionWorkflowId, resourceId: binding.workspace, timezone: zone, ...schedule,
      inputData: { id, token, slack: binding.slack },
      metadata: {
        scope: scopeId(binding),
        title: action.kind === 'message' ? action.text.slice(0, 120) : action.title,
        cadence: 'everyMinutes' in when ? `Every ${when.everyMinutes} minute(s)` : 'cron' in when ? when.cron : 'Once',
      },
    });
    return scheduleView(created);
  } catch (error) {
    if (error instanceof Error && 'id' in error && error.id === 'SCHEDULES_INVALID_TIMING') {
      return { error: 'Choose a valid cadence with a future occurrence.' };
    }
    console.error('Cowork could not save a Mastra schedule.', error instanceof Error ? error.name : 'Unknown error');
    return { error: 'Cowork could not confirm the schedule. List schedules before trying again.' };
  }
}

const scheduleWrites = new WeakMap<RequestContext, Map<string, ReturnType<typeof saveSchedule>>>();

export const scheduleAction = createTool({
  id: 'scheduleAction',
  description: 'Schedule a message in this conversation or queue a task for this agent later. Checks the task worker’s capabilities before saving. Supports recurring intervals, cron, and one-time delivery. Use only on explicit participant request.',
  inputSchema,
  outputSchema: scheduleResult,
  execute: async (input, context) => {
    const requestContext = context?.requestContext;
    if (!requestContext) return unavailable;
    let writes = scheduleWrites.get(requestContext);
    if (!writes) {
      writes = new Map();
      scheduleWrites.set(requestContext, writes);
    }
    const key = JSON.stringify(input);
    const existing = writes.get(key);
    if (existing) return existing;
    const operation = saveSchedule(input, requestContext).then(result => {
      if (input.action.kind === 'task') {
        if ('error' in result) reportScheduledTask(requestContext, result.error);
        else if (result.id && result.nextRun) {
          const due = new Intl.DateTimeFormat('en-CA', {
            timeZone: result.timeZone, dateStyle: 'medium', timeStyle: 'short',
          }).format(new Date(result.nextRun));
          reportScheduledTask(requestContext, `Task scheduled: ${input.action.title}. ${result.cadence}. Next run ${due} (${result.timeZone}). Results will appear in Tasks after each run.`);
        }
      }
      return result;
    });
    writes.set(key, operation);
    return operation;
  },
});

export const listScheduledActions = createTool({
  id: 'listScheduledActions',
  description: 'List the current participant’s active and paused Mastra schedules in this conversation.',
  inputSchema: z.object({}),
  outputSchema: z.union([z.object({ schedules: z.array(scheduleViewSchema) }), scheduleError]),
  execute: async (_input, context) => {
    const binding = bindingFor(context?.requestContext);
    if (!binding) return unavailable;
    const schedules = await binding.schedules.list({
      workflowId: scheduledActionWorkflowId, resourceId: binding.workspace,
    });
    return { schedules: schedules.filter((schedule) => ownsSchedule(binding, schedule)).map(scheduleView) };
  },
});

export const manageScheduledAction = createTool({
  id: 'manageScheduledAction',
  description: 'Pause, resume, or cancel the current participant’s Mastra schedule in this conversation on explicit request. Use listScheduledActions to find its ID.',
  inputSchema: z.object({ id: z.string().min(1), action: z.enum(['pause', 'resume', 'cancel']) }),
  outputSchema: scheduleResult,
  execute: async ({ id, action }, context) => {
    const binding = bindingFor(context?.requestContext);
    if (!binding) return unavailable;
    const { schedules } = binding;
    const schedule = await schedules.get(id);
    if (!schedule || !ownsSchedule(binding, schedule) || schedule.status === 'completed') {
      return { error: 'Schedule not found in this conversation.' };
    }
    if (action === 'cancel') {
      await schedules.delete(schedule.id);
      return { id: schedule.id, status: 'canceled' };
    }
    return scheduleView(await schedules[action](schedule.id));
  },
});
