import type { CardElement } from 'chat';

export type ChannelApprovalCard = { ID: string; Tool: string; Preview?: string; Scope?: string };
export const approvalActions = { ca1: 'once', caa: 'always', cad: 'decline' } as const;
export type ChannelDecision = (typeof approvalActions)[keyof typeof approvalActions];

export function readApprovalAction(actionId: string, value?: string) {
  if (!value || !/^[a-f0-9]{32}$/.test(value) || !Object.hasOwn(approvalActions, actionId)) return;
  return { id: value, decision: approvalActions[actionId as keyof typeof approvalActions] };
}

export function toolApprovalCard({ ID, Tool, Preview, Scope }: ChannelApprovalCard, slack = false): CardElement {
  const scope = Scope?.startsWith('arguments:') ? 'these exact inputs' :
    Scope?.startsWith('connection:') ? 'this tool and account' : 'this tool';
  return {
    type: 'card',
    title: 'Approve ' + Tool,
    children: [
      ...(Preview ? [{ type: 'text' as const, content: slack ? Preview.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;') : Preview }] : []),
      { type: 'text', content: 'Always approve saves approval for ' + scope + ' for you.' },
      { type: 'actions', children: [
        { type: 'button', id: 'ca1', value: ID, label: 'Approve once', style: 'primary' },
        { type: 'button', id: 'caa', value: ID, label: 'Always approve' },
        { type: 'button', id: 'cad', value: ID, label: 'Decline' },
      ] },
    ],
  };
}
