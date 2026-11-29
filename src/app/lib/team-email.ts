import { after } from 'next/server';
import { appLink, emailConfig, sendEmail } from './email';
import { renderEmail } from './email-template';

export const teamInviterHeader = 'x-cowork-team-inviter';

export function teamInvitationEmail(inviter: string, role: string, link: URL) {
  return renderEmail({
    subject: 'Invitation to join a team in Cowork',
    preview: `${inviter} invited you to join their workspace.`,
    heading: 'You’re invited to Cowork',
    introduction: `${inviter} invited you to join their Cowork workspace. Use this email address when you sign in or create your account.`,
    details: { label: 'Your role', value: role, note: 'This single-use link expires in seven days.' },
    action: { label: 'Join workspace', link },
    footer: 'If you weren’t expecting this invitation, you can ignore this email.',
  });
}

export function notifyTeamInviter(headers: Headers, teammate: { name: string; email: string }, origin: string) {
  const encoded = headers.get(teamInviterHeader);
  if (!encoded) return;
  const config = emailConfig();
  const link = appLink('/settings?section=members', origin);
  if (!config || !link) return;
  const inviter = Buffer.from(encoded, 'base64url').toString('utf8');
  after(async () => {
    try {
      await sendEmail(config, inviter, renderEmail({
        subject: 'Your teammate joined Cowork',
        preview: `${teammate.name} accepted your invitation.`,
        heading: 'Your teammate joined',
        introduction: `${teammate.name} accepted your invitation and can now work with your team in Cowork.`,
        details: { label: 'Team member', value: teammate.name, note: teammate.email },
        action: { label: 'View team', link },
        footer: 'Cowork sends this email when someone accepts your workspace invitation.',
      }));
    } catch (error) {
      console.warn('Cowork team acceptance email could not be sent:', error instanceof Error ? error.name : 'Unknown error');
    }
  });
}
