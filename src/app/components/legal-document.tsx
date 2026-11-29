import type { ReactNode } from 'react';
import { LandingFooter, LandingHeader } from './landing-navigation';
import styles from './legal-document.module.css';

export function LegalDocument({ page, title, children }: {
  page: 'privacy' | 'terms';
  title: string;
  children: ReactNode;
}) {
  return <div className={`landing ${styles.page}`}>
    <LandingHeader currentPage={page} />
    <main className={`landing-wrap ${styles.main}`}>
      <article className={styles.document} aria-labelledby="legal-title">
        <header>
          <h1 id="legal-title">{title}</h1>
          <p>Effective <time dateTime="2026-11-29">November 29, 2026</time></p>
        </header>
        {children}
      </article>
    </main>
    <LandingFooter currentPage={page} />
  </div>;
}
