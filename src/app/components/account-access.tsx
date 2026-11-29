import { useId, type ReactNode } from 'react';
import Image from 'next/image';
import Link from 'next/link';
import {
  BellIcon, ChatBubbleLeftRightIcon, CheckCircleIcon, DocumentTextIcon, FolderIcon, PhotoIcon, RectangleGroupIcon,
} from '@heroicons/react/24/outline';
import developer from '../assets/agents/developer.webp';
import styles from './account-access.module.css';

export type AccountMode = 'login' | 'signup';

export function AccountAccess({ children }: { children: ReactNode }) {
  const previewTitle = useId();

  return <section className={styles.layout}>
    <div className={styles.formColumn}>
      {children}
      <nav className={styles.legalLinks} aria-label="Legal">
        <Link href="/privacy">Privacy Policy</Link>
        <Link href="/terms">Terms of Service</Link>
      </nav>
    </div>
    <aside className={styles.previewStage} aria-labelledby={previewTitle}>
      <div className={styles.preview}>
        <header className={styles.previewHeader}>
          <div>
            <h2 id={previewTitle}>Launch page</h2>
            <p>Example workspace</p>
          </div>
          <span className={styles.review}><CheckCircleIcon aria-hidden="true" /> Ready for review</span>
        </header>
        <div className={styles.previewBody}>
          <section className={styles.conversation}>
            <h3><ChatBubbleLeftRightIcon aria-hidden="true" /> Conversation</h3>
            <div className={styles.messages}>
              <p className={styles.request}>Build a launch page for the beta with a signup form.</p>
              <div className={styles.reply}>
                <Image src={developer} width={36} height={36} alt="" unoptimized />
                <div>
                  <strong>Developer agent</strong>
                  <p>The launch page is ready for review. I’ve attached the plan, preview, and screenshot.</p>
                </div>
              </div>
              <p className={styles.request}>Remind me tomorrow at 9 AM to review it.</p>
            </div>
          </section>
          <div className={styles.previewDetails}>
            <section className={styles.artifacts}>
              <h3><FolderIcon aria-hidden="true" /> Task artifacts</h3>
              <ul role="list">
                <li><DocumentTextIcon aria-hidden="true" /> Implementation plan</li>
                <li><RectangleGroupIcon aria-hidden="true" /> Sandbox preview</li>
                <li><PhotoIcon aria-hidden="true" /> UI screenshot</li>
              </ul>
            </section>
            <section className={styles.reminder}>
              <h3><BellIcon aria-hidden="true" /> Reminder</h3>
              <p><strong>Review the launch page</strong></p>
              <p>Tomorrow at 9:00 AM</p>
            </section>
          </div>
        </div>
      </div>
    </aside>
  </section>;
}

export function AccountModeSwitch({ signup, disabled, onSwitch }: {
  signup: boolean;
  disabled?: boolean;
  onSwitch: () => void;
}) {
  return <p className={styles.switch}>
    {signup ? 'Already have an account?' : 'New to Cowork?'}{' '}
    <button type="button" className={styles.textButton} disabled={disabled} onClick={onSwitch}>
      {signup ? 'Sign in' : 'Create account'}
    </button>
  </p>;
}
