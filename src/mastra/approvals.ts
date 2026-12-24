import { createHash, randomUUID } from 'node:crypto';
import type { RequireToolApprovalFn } from '@mastra/core/tools';
import { z } from 'zod';
import { socialReadTools } from './tools/social.ts';

export const githubIssueApproval = 'github_create_issue';

export function confirmedGitHubIssue(result: unknown) {
  const number = (result as { data?: { number?: unknown } } | undefined)?.data?.number;
  return typeof number === 'number' && Number.isSafeInteger(number) && number > 0 ? number : undefined;
}

const repositoryName = z.string().regex(/^[A-Za-z0-9_.-]{1,100}$/).refine((name) => name !== '.' && name !== '..');
export const githubIssueInput = z.object({
  connection_id: z.string().min(1).max(120),
  owner: repositoryName,
  repo: repositoryName,
  title: z.string().min(1).max(256).refine((title) => Boolean(title.trim())),
  body: z.string().max(48 * 1024).optional(),
});

export type GitHubIssueApproval = {
  Kind: typeof githubIssueApproval;
  ConnectionID: string;
  ConnectionLabel?: string;
  Owner: string;
  Repo: string;
  Title: string;
  Body: string;
};

export type ToolGrant = { Tool: string; Scope: string };
export type ToolApprovalRequest = ToolGrant & {
  RunID: string;
  ToolCallID: string;
  Args: Record<string, unknown>;
};
export type ToolApprovalResume = Pick<ToolApprovalRequest, 'RunID' | 'ToolCallID' | 'Tool'> & { Declined?: boolean };
export const webApprovalRequired = 'This tool needs approval. Repeat the request in Cowork web chat to review it.';

export function workspaceRunId(workspace?: string): string | undefined {
  return workspace ? `cowork:${workspace}:${randomUUID()}` : undefined;
}

function canonical(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(canonical);
  if (value && typeof value === 'object') {
    return Object.fromEntries(Object.entries(value).sort(([a], [b]) => a < b ? -1 : a > b ? 1 : 0)
      .map(([key, item]) => [key, canonical(item)]));
  }
  return value;
}

export function toolApprovalScope(tool: string, args: Record<string, unknown>): string {
  if (tool === 'ssh_run' || tool === 'mastra_workspace_execute_command' || tool.startsWith('mastra_workspace_computer_')) {
    return 'arguments:' + createHash('sha256').update(JSON.stringify(canonical(args))).digest('hex');
  }
  const connection = args.connection_id ?? args.connectionId;
  return typeof connection === 'string' ? 'connection:' + connection : '';
}

export function requireToolApproval(grants: readonly ToolGrant[] = []): RequireToolApprovalFn {
  return ({ toolName, args }) => {
    // These tools bind schedules to the current requester and conversation.
    if (['scheduleAction', 'listScheduledActions', 'manageScheduledAction', ...socialReadTools].includes(toolName)) return false;
    const scope = toolApprovalScope(toolName, args);
    return !grants.some(({ Tool, Scope }) => Tool === toolName && Scope === scope);
  };
}

export function pendingToolApproval(output: { runId?: string; suspendPayload?: unknown }): ToolApprovalRequest | undefined {
  const pending = z.object({ toolName: z.string().min(1), toolCallId: z.string().min(1), args: z.record(z.string(), z.unknown()) })
    .safeParse(output.suspendPayload);
  if (!output.runId || !pending.success) return;
  const { toolName, toolCallId, args } = pending.data;
  return {
    Tool: toolName, Scope: toolApprovalScope(toolName, args), RunID: output.runId, ToolCallID: toolCallId, Args: args,
  };
}
