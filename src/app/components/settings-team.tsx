import { useRef, useState } from 'react';
import { Button } from './button';
import { Input } from './input';
import { Select } from './select';
import type { TeamInvitation, TeamInvitationResult, TeamMember, TeamRole } from '../lib/team';

export function MemberList({ members, viewerId, busy, changeRole }: {
  members: TeamMember[];
  viewerId: string;
  busy: boolean;
  changeRole: (id: string, role: TeamRole) => void;
}) {
  return (
    <ul role="list" className="settings-member-list overflow-hidden rounded-xl border">
      {[...members].sort((a, b) => a.Name.localeCompare(b.Name) || a.Email.localeCompare(b.Email)).map((member) => {
        const initials = member.Name.trim().split(/\s+/).slice(0, 2).map((word) => Array.from(word)[0] ?? '').join('').toUpperCase();
        const nextRole = member.Role === 'Member' ? 'Administrator' : 'Member';
        return (
          <li key={member.ID} className="flex flex-wrap items-center justify-between gap-3 px-4 py-4 sm:px-6">
            <div className="flex w-full min-w-0 items-center gap-x-4 sm:w-auto sm:flex-1">
              <span className="avatar settings-member-avatar shrink-0" aria-hidden="true">{initials}</span>
              <div className="min-w-0 flex-1">
                <strong className="block truncate text-sm/6">{member.Name}</strong>
                <a className="settings-member-email block wrap-anywhere text-xs/5 hover:underline"
                  href={`mailto:${encodeURIComponent(member.Email).replace('%40', '@')}`}>{member.Email}</a>
              </div>
            </div>
            <div className="flex flex-wrap items-center gap-3 pl-16 sm:pl-0">
              <span className="settings-member-role text-sm/6">{member.Role}</span>
              {member.Role !== 'Owner' && member.ID !== viewerId && (
                <Button variant="quiet" type="button" disabled={busy} aria-label={`Make ${member.Name} ${nextRole.toLowerCase()}`}
                  onClick={() => changeRole(member.ID, nextRole)}>
                  {nextRole === 'Administrator' ? 'Make administrator' : 'Make member'}
                </Button>
              )}
            </div>
          </li>
        );
      })}
    </ul>
  );
}

export function TeamInvitations({ invitations, busy, createInvite, revokeInvite }: {
  invitations: TeamInvitation[];
  busy: boolean;
  createInvite: (email: string, role: TeamRole) => Promise<TeamInvitationResult | undefined>;
  revokeInvite: (id: string) => Promise<boolean>;
}) {
  const [created, setCreated] = useState<TeamInvitationResult>();
  const [status, setStatus] = useState('');
  const input = useRef<HTMLInputElement>(null);
  const activeLink = created && invitations.some(({ ID, Status }) => ID === created.id && Status === 'Pending') ? created : undefined;

  async function sendInvite(email: string, role: TeamRole) {
    setStatus('');
    const invite = await createInvite(email, role);
    if (!invite) return false;
    setCreated(invite);
    setStatus(invite.sent ? `Invitation emailed to ${invite.email}.` :
      'Cowork couldn’t confirm the email was sent. You can resend the invitation or share the link.');
    return true;
  }

  async function copyLink(link: string) {
    try {
      await navigator.clipboard.writeText(link);
      setStatus('Invite link copied.');
    } catch {
      input.current?.focus();
      input.current?.select();
      setStatus('Invite link selected and ready to copy.');
    }
  }

  return <div className="stack">
    <form className="stack" onSubmit={async (event) => {
      event.preventDefault();
      const form = event.currentTarget;
      const data = new FormData(form);
      const email = String(data.get('email')).trim().toLowerCase();
      if (await sendInvite(email, data.get('role') as TeamRole)) form.reset();
    }}>
      <div className="flex flex-wrap items-end gap-3">
        <label className="min-w-44 flex-1">Teammate’s email<Input name="email" type="email" autoComplete="email" maxLength={254} required /></label>
        <label className="min-w-36">Role<Select name="role" defaultValue="Member">
          <option>Member</option>
          <option>Administrator</option>
        </Select></label>
      </div>
      <p className="text-sm">Members can use the workspace. Administrators can also manage settings and team access.</p>
      <div><Button type="submit" disabled={busy}>Send invitation</Button></div>
    </form>
    <p className={status ? 'text-sm wrap-anywhere' : 'sr-only'} role="status">{status}</p>
    {activeLink && <div className="flex flex-wrap items-end gap-3">
      <label className="min-w-0 flex-1 wrap-anywhere">Invite link for {activeLink.email}
        <Input ref={input} value={activeLink.link} readOnly />
      </label>
      <Button variant="quiet" type="button" onClick={() => void copyLink(activeLink.link)}>Copy link</Button>
    </div>}
    <section className="stack" aria-labelledby="team-invitation-history">
      <h3 id="team-invitation-history">Invitation status</h3>
      {invitations.length === 0 ? <p className="text-sm">No invitations yet.</p> :
        <ul role="list" className="settings-member-list overflow-hidden rounded-xl border">
          {invitations.map((invite) => {
            const pending = invite.Status === 'Pending';
            const timestamp = invite.AcceptedAt ?? invite.RevokedAt ?? invite.Expires;
            const date = new Date(timestamp).toLocaleDateString(undefined, { dateStyle: 'medium' });
            return <li key={invite.ID} className="flex flex-wrap items-center justify-between gap-3 px-4 py-3 sm:px-6">
              <div className="min-w-0">
                <strong className="block break-all text-sm/6">{invite.Email}</strong>
                <p className="settings-member-role text-xs/5">{invite.Role} · {pending && 'Expires '}<time dateTime={timestamp}>{date}</time></p>
                {pending && <p className="settings-member-role text-xs/5">{invite.EmailStatus === 'Sent' ? 'Email sent' :
                  invite.EmailStatus === 'Link only' ? 'Link created' : 'Email unconfirmed'}</p>}
              </div>
              <div className="flex flex-wrap items-center gap-2">
                <span className={`status ${invite.Status === 'Accepted' ? 'review' : ''}`}>{invite.Status}</span>
                {pending && <Button variant="quiet" type="button" disabled={busy} aria-label={`Resend invitation to ${invite.Email}`}
                  onClick={() => void sendInvite(invite.Email, invite.Role)}>Resend</Button>}
                {pending && <Button variant="quiet" type="button" disabled={busy} aria-label={`Revoke invitation for ${invite.Email}`}
                  onClick={async () => {
                    if (!await revokeInvite(invite.ID)) return;
                    if (created?.id === invite.ID) setCreated(undefined);
                    setStatus('Invitation revoked.');
                  }}>Revoke</Button>}
              </div>
            </li>;
          })}
        </ul>}
    </section>
  </div>;
}
