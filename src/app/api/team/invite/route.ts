import type { NextRequest } from 'next/server';
import { appLink, emailConfig, sendEmail } from '../../../lib/email';
import { teamInvitationEmail } from '../../../lib/team-email';
import { teamJoinPath, type TeamInvitation, type TeamInvitationResult } from '../../../lib/team';

const encore = 'http://127.0.0.1:4000/api/team/invite';
const noStore = { 'Cache-Control': 'no-store' };

export async function POST(request: NextRequest) {
  if (!request.headers.get('content-type')?.startsWith('application/json')) {
    return Response.json({ error: 'Use a JSON request.' }, { status: 415, headers: noStore });
  }
  const headers = new Headers({ 'Content-Type': 'application/json' });
  for (const name of ['cookie', 'origin']) {
    const value = request.headers.get(name);
    if (value) headers.set(name, value);
  }
  const link = appLink(teamJoinPath, request.nextUrl.origin);
  if (!link) return Response.json({ error: 'Cowork could not create a workspace link.' }, { status: 503, headers: noStore });

  let grant: { id: string; token: string; email: string; inviter: string; invites: TeamInvitation[] };
  try {
    const response = await fetch(encore, {
      method: 'POST', headers, body: request.body, duplex: 'half', signal: AbortSignal.timeout(8000),
    } as RequestInit);
    const data = await response.json();
    if (!response.ok) return Response.json(data, { status: response.status, headers: noStore });
    grant = data;
  } catch {
    return Response.json({ error: 'Cowork could not create the invitation.' }, { status: 502, headers: noStore });
  }
  link.hash = new URLSearchParams({ invite: grant.token }).toString();
  const invitation = grant.invites.find(({ ID }) => ID === grant.id);
  const config = emailConfig();
  const result: TeamInvitationResult = { id: grant.id, email: grant.email, sent: false, link: link.href, invites: grant.invites };
  if (config && invitation) {
    try {
      await sendEmail(config, grant.email, teamInvitationEmail(grant.inviter, invitation.Role, link));
      result.sent = true;
    } catch (error) {
      console.warn('Cowork team invitation email could not be sent:', error instanceof Error ? error.name : 'Unknown error');
    }
  }
  if (result.sent) {
    try {
      const response = await fetch(encore + '/sent', {
        method: 'POST', headers, body: JSON.stringify({ Token: grant.token }), signal: AbortSignal.timeout(5000),
      });
      if (response.ok) result.invites = (await response.json()).invites;
      else console.warn('Cowork could not record invitation email status:', response.status);
    } catch (error) {
      console.warn('Cowork could not record invitation email status:', error instanceof Error ? error.name : 'Unknown error');
    }
  }
  return Response.json(result, { status: 201, headers: noStore });
}
