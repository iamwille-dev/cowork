import type { Metadata } from 'next';
import Link from 'next/link';
import { LegalDocument } from '../components/legal-document';

export const metadata: Metadata = {
  title: 'Terms of Service | Cowork',
  description: 'Read the terms for using Cowork workspaces, AI agents, and connected services.',
};

export default function TermsPage() {
  return <LegalDocument page="terms" title="Terms of Service">
    <section>
      <h2>Using Cowork</h2>
      <p>These terms apply when you use Cowork, including as a guest or through a connected service. By using Cowork, you agree to these terms. If you use Cowork for an organization, you confirm that you have authority to act on its behalf.</p>
    </section>

    <section>
      <h2>Accounts and workspaces</h2>
      <p>Provide accurate account information and keep your sign-in credentials and invitation links secure. Workspace owners and administrators manage membership and permissions. Invite people and share conversations only when you have permission to share the content they will be able to see.</p>
    </section>

    <section>
      <h2>Your content and permissions</h2>
      <p>You retain the rights you have in the content you submit. You give Cowork permission to store, process, and share it with authorized recipients as needed to provide the features you use. This includes using service providers and making content available under your workspace and sharing settings.</p>
      <p>Connect only accounts and resources you have permission to use. When you authorize an integration or schedule a task, you allow Cowork to act within the permissions you grant. Review those permissions, schedules, and intended recipients before enabling them. Connected services may have their own terms and privacy policies.</p>
    </section>

    <section>
      <h2>AI output and actions</h2>
      <p>Agents can make mistakes, produce incomplete or inaccurate results, and create changes in connected systems when you authorize them. Review outputs, code, and proposed actions before you rely on them or share them. Use qualified human review for decisions that require professional judgment.</p>
    </section>

    <section>
      <h2>Acceptable use</h2>
      <p>Use Cowork lawfully and respect other people’s privacy and rights. Prohibited uses include accessing accounts or systems without permission, distributing malicious software or unsolicited bulk messages, interfering with the service, bypassing access controls, and impersonating others.</p>
    </section>

    <section>
      <h2>Availability and ending access</h2>
      <p>Features may change, be interrupted, or depend on third-party services. You can stop using Cowork at any time. We may restrict or suspend access to address misuse, security risks, or legal requirements. The <Link href="/privacy#data-deletion">Privacy Policy</Link> explains how to request deletion.</p>
    </section>

    <section>
      <h2>Warranties and liability</h2>
      <p>To the extent permitted by law, Cowork is provided as available and without implied warranties, and Cowork’s liability excludes indirect or consequential losses arising from use of the service. Rights and remedies that applicable law guarantees continue to apply.</p>
    </section>

    <section>
      <h2>Changes to these terms</h2>
      <p>We’ll post updates here and revise the effective date. Where required, we’ll provide additional notice or ask you to accept the changes.</p>
    </section>

    <section>
      <h2>Contact</h2>
      <p>For questions about these terms, email <a href="mailto:privacy@hirecowork.com">privacy@hirecowork.com</a>.</p>
    </section>
  </LegalDocument>;
}
