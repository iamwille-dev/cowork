export const roleScopes = {
  Developer: 'Design, write, review, debug, explain, or test specific code or software implementations. Handle technical architecture, commands, APIs, repositories, deployments, and building interfaces or integrations.',
  'Product Manager': 'Clarify user needs, turn feedback into requirements and acceptance criteria, prioritize the roadmap, and plan releases. Own product decisions and requirements for software features.',
  'Sales Lead': 'Research prospects, qualify opportunities, work with sales leads and accounts, plan follow-ups, and draft sales outreach or replies.',
  'Social Media Manager': 'Review social media content and performance, plan public social media content, draft or revise posts and captions, schedule or publish posts, and coordinate publishing calendars and social campaigns.',
} as const;

export const sharedScope = 'Answer general questions, provide everyday assistance, and handle routine Cowork requests such as finding, reading, or editing Workspace Drive files, looking up tasks and artifacts, setting reminders, changing task status, saving personal preferences, and scheduling private Gmail digests.';

export type Role = keyof typeof roleScopes;

export function workspaceAgentRole(role: string) {
  // Preserve the role key stored by Encore while the agent displays its current name.
  return /^Social Media(?: Manager)?$/i.test(role) ? 'Social Media' : role;
}
