export const teamJoinPath = '/conversations?join=1';

export type TeamRole = 'Member' | 'Administrator';
export type TeamMember = { ID: string; Name: string; Email: string; Role: TeamRole | 'Owner' };
export type TeamInvitation = {
  ID: string;
  Email: string;
  Role: TeamRole;
  Status: 'Pending' | 'Accepted' | 'Expired' | 'Revoked';
  EmailStatus: 'Sent' | 'Unconfirmed' | 'Link only';
  Expires: string;
  AcceptedAt?: string;
  RevokedAt?: string;
};

export type TeamInvitationResult = {
  id: string;
  email: string;
  sent: boolean;
  link: string;
  invites: TeamInvitation[];
};
