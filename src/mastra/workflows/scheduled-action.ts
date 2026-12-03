import { createStep, createWorkflow } from '@mastra/core/workflows';
import { z } from 'zod';
import type { ChannelActor } from '../channels/tools.ts';
import { scheduledActionWorkflowId } from '../tools/scheduled-actions.ts';

const inputSchema = z.object({
  id: z.string(),
  token: z.string(),
  slack: z.object({
    Agent: z.custom<ChannelActor['Agent']>(value => typeof value === 'string').optional(),
    Installation: z.string(),
    WorkspaceID: z.string(),
    SenderID: z.string(),
    Conversation: z.string(),
  }).optional(),
});
const outputSchema = z.object({ delivered: z.boolean() });
type ChannelDelivery = {
  Text: string;
  Actor?: ChannelActor;
  Telegram?: { Token: string; ChatID: string; TopicID?: string };
};

const deliver = createStep({
  id: 'deliver',
  inputSchema,
  outputSchema,
  execute: async ({ inputData: { id, token, slack }, runId, mastra }) => {
    const schedule = await mastra.schedules.get(id);
    if (!schedule || schedule.workflowId !== scheduledActionWorkflowId ||
        (schedule.status !== 'active' && schedule.status !== 'completed') || schedule.lastRunId !== runId) {
      return { delivered: false };
    }
    const postSlack = slack && await (await import('../channels/slack.ts')).scheduledSlackDelivery(slack);
    if (slack && !postSlack) {
      await mastra.schedules.delete(id);
      return { delivered: false };
    }
    const response = await fetch('http://127.0.0.1:4000/internal/schedule-fire', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${token}` },
      body: JSON.stringify({ ID: id, RunID: runId }),
      signal: AbortSignal.timeout(12_000),
    });
    if (response.status === 410) {
      // A removed member, agent, thread, or integration cannot authorize future runs.
      await mastra.schedules.delete(id);
      return { delivered: false };
    }
    if (!response.ok) throw new Error(`Cowork scheduled action failed (HTTP ${response.status}).`);
    if (response.status === 204) return { delivered: true };
    const { Actor, Text, Telegram } = await response.json() as ChannelDelivery;
    if (Telegram) {
      const sent = await fetch(`https://api.telegram.org/bot${Telegram.Token}/sendMessage`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          chat_id: Telegram.ChatID, text: Text,
          ...(Telegram.TopicID && { message_thread_id: Number(Telegram.TopicID) }),
        }),
        signal: AbortSignal.timeout(10_000),
      }).catch(() => undefined);
      if (!sent?.ok || !(await sent.json().catch(() => ({})) as { ok?: boolean }).ok) {
        throw new Error('Telegram could not deliver the scheduled message.');
      }
    } else if (Actor && postSlack) {
      await postSlack(Actor, Text);
    }
    return { delivered: true };
  },
});

export const scheduledActionWorkflow = createWorkflow({
  id: scheduledActionWorkflowId,
  inputSchema,
  outputSchema,
}).then(deliver).commit();
