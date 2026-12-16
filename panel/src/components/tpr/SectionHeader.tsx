import type { ReactNode } from 'react';
import { Link, useLocation } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import { sections } from './sections';
import styles from './SectionHeader.module.scss';

export function SectionHeader({
  section,
  actions,
}: {
  section: keyof typeof sections;
  actions?: ReactNode;
}) {
  const { t } = useTranslation();
  const { pathname, search } = useLocation();
  const params = new URLSearchParams(search);
  const path = pathname.replace(/\/$/, '');
  const advanced =
    path === '/settings' && (params.has('field') || params.get('view') === 'advanced');
  const current = advanced ? '/settings?view=advanced' : path;
  const title = t(`tpr.nav.${section}`);
  return (
    <header className={styles.header}>
      <h1>{title}</h1>
      <nav aria-label={title}>
        {sections[section].map(({ to, label }) => (
          <Link key={to} to={to} aria-current={current === to ? 'page' : undefined}>
            {t(label)}
          </Link>
        ))}
      </nav>
      {actions && <div className={styles.actions}>{actions}</div>}
    </header>
  );
}
