import type { Metadata } from 'next';
import { LegalDocument } from '../components/legal-document';

export const metadata: Metadata = {
  title: 'Privacy Policy | Cowork',
  description: 'Learn what information Cowork collects, how it uses connected account data, and how to request deletion.',
};

export default function PrivacyPage() {
  return <LegalDocument page="privacy" title="Privacy Policy">
    <section>
      <h2>Scope</h2>
      <p>This policy applies to Cowork’s website and service, including shared workspaces, AI agents, guest conversations, and optional integrations.</p>
    </section>

    <section>
      <h2>Information we collect</h2>
      <ul>
        <li><strong>Account and workspace details.</strong> We collect your name, email address, sign-in and workspace identifiers, membership, and roles. When you invite someone by email, we process their address and the invitation status.</li>
        <li><strong>Workspace content.</strong> We store conversation messages, agent replies and saved memory, tasks, reminders, uploaded files, and artifacts such as plans, screenshots, and previews. We also store schedules and their results.</li>
        <li><strong>Connected accounts.</strong> If you connect a service, we store details such as its account identifier or label, the permissions you grant, and the credentials needed to keep the connection working. The data accessed depends on the service and the action requested.</li>
        <li><strong>Device and activity information.</strong> Cowork uses session cookies to keep you signed in and browser storage to remember your theme. We record activity such as when an agent used a connection and whether it succeeded, and when someone accessed a workspace file.</li>
      </ul>
    </section>

    <section>
      <h2>How we use and share information</h2>
      <p>We use information to operate and secure Cowork, verify sign-ins, deliver emails, respond to requests, and run the conversations, tasks, schedules, and integrations you use. We may also disclose information when required by law or to protect the security of the service and its users.</p>
      <p>Clerk handles sign-in and Amazon SES delivers service emails. When an agent runs, Cowork sends relevant conversation history, instructions, and any tool or file content needed for the request to OpenRouter and the underlying model provider to generate or check results. Hosting and storage providers process information needed to run the service.</p>
      <p>Workspace members can see shared content according to their permissions. Guests can see the history and replies in a conversation shared with them. When you use a connected Slack or Telegram conversation, people with access there can see replies and any tool results included in them. Cowork can mirror eligible conversations into the workspace.</p>
    </section>

    <section>
      <h2>Data from connected services</h2>
      <p><strong>Google and Gmail.</strong> When you authorize Gmail, Cowork stores your mailbox identifier, address, and an encrypted refresh token. An agent with access can search and read email, including headers and message text, to answer requests or generate a private unread-mail digest you schedule. Relevant email content may be sent to the AI providers described above to produce those results. Cowork may save the resulting replies and digests. You can disconnect Gmail in Cowork or <a href="https://myaccount.google.com/connections">revoke access in your Google Account</a>.</p>
      <p><strong>Instagram and Facebook.</strong> When you connect an Instagram professional account or Facebook Page, Cowork reads and stores its identifier, label, and encrypted access credentials. For Instagram Unified Login, Cowork also stores Meta’s business and login configuration identifiers. Meta’s Unified Login flow can request messaging permission. Cowork uses the connection for read-only access to published posts, including text or captions, links, and timestamps. Relevant content may be included in AI requests and saved replies.</p>
      <p><strong>Other connections.</strong> Depending on the permissions you grant, Cowork can process repository data from Git providers, host details and output from a connected SSH server, and messages or account identifiers from connected messaging services. Each provider handles information under its own privacy policy when you use its service.</p>
    </section>

    <section>
      <h2>Retention and security</h2>
      <p>We keep account and workspace records as needed to operate the service and preserve shared work. We may retain records in backups and keep records needed for security, dispute resolution, or legal obligations. We use access controls and encrypt stored integration credentials.</p>
    </section>

    <section id="data-deletion">
      <h2>Your choices and data deletion</h2>
      <p>In Cowork settings, workspace owners can remove agent grants or disconnect accounts. Disconnecting a Gmail, Instagram, or Facebook connection removes its saved credentials and grants from the active service. To remove the app’s authorization at the source, use the provider’s settings. Replies, task results, and activity records created before disconnection may still remain in Cowork.</p>
      <p>Email <a href="mailto:privacy@hirecowork.com">privacy@hirecowork.com</a> with privacy questions or to request access to, correction of, or deletion of personal information, including data Cowork received from Google, Facebook, or Instagram. Include your Cowork account email, workspace name, and a description of the connected account or records involved. We may ask you to verify your identity and will handle the request under applicable law.</p>
    </section>

    <section>
      <h2>Changes to this policy</h2>
      <p>We’ll post updates here and revise the effective date. Where required, we’ll provide additional notice or ask for consent.</p>
    </section>
  </LegalDocument>;
}
