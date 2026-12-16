import { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Link, useSearchParams } from 'react-router-dom';
import { Button } from '@/components/ui/Button';
import { Collapsible } from '@/components/ui/Collapsible';
import { Skeleton } from '@/components/ui/Skeleton';
import {
  Badge,
  Empty,
  Note,
  Page,
  PageHeader,
  Panel,
  Pills,
  PrivateText,
  ProviderIcon,
  ProviderName,
  ResourceError,
} from '@/components/tpr/Ui';
import { formatDuration, formatWhen } from '@/features/quota/chart/chartModel';
import { RoutingPage } from '@/features/routing/RoutingPage';
import { useHeaderRefresh } from '@/hooks/useHeaderRefresh';
import { useNow } from '@/hooks/useNow';
import { useTprResource } from '@/hooks/useTprResource';
import { tprApi, type RouterPool } from '@/services/api/tpr';
import { EmailVisibility } from './EmailVisibility';
import { AccountWindows } from './AccountWindows';
import { RankingPanel, TrafficPanel, WindowsPanel, type PoolSettingsProps } from './PoolSettings';
import { useAccountName } from './useAccountName';
import { useRouterActions } from './useRouterActions';
import { sessionCounts } from './sessionCounts';
import styles from './RouterPage.module.scss';

const REFRESH_MS = 15_000;
/** The pool the page opens on. */
const DEFAULT_POOL = 'codex';

function AccountLabel({ pool, id }: { pool: RouterPool; id: string }) {
  const nameFor = useAccountName();
  const index = pool.accounts.findIndex((item) => item.id === id);
  return index < 0 ? <PrivateText text={id || '—'} /> : nameFor(pool.accounts[index], index);
}

export function RouterPage() {
  const { t } = useTranslation();
  const { data, loading, error, errorStatus, refresh } = useTprResource(
    () => tprApi.routerPools(30),
    [],
    { intervalMs: REFRESH_MS }
  );
  useHeaderRefresh(refresh);

  const [advancedOpen, setAdvancedOpen] = useState(false);
  const [params, setParams] = useSearchParams();
  const { busy, act } = useRouterActions(refresh);
  const pools = data ?? [];
  const provider = params.get('provider') ?? DEFAULT_POOL;
  const pool = pools.find((item) => item.provider === provider) ?? pools[0];

  return (
    <Page>
      <PageHeader
        title={t('tpr.router.title')}
        actions={
          pool ? (
            <>
              <EmailVisibility />
              <Button
                variant="secondary"
                disabled={busy}
                onClick={() => void act(() => tprApi.routerRefresh(pool.provider))}
              >
                {t('tpr.router.recheck')}
              </Button>
            </>
          ) : undefined
        }
      />

      {pools.length > 0 && (
        <Pills
          ariaLabel={t('tpr.router.pool_filter')}
          active={pool?.provider ?? provider}
          onChange={(provider) => setParams({ provider }, { replace: true })}
          options={pools.map((item) => ({
            id: item.provider,
            icon: <ProviderIcon provider={item.provider} />,
            label: <ProviderName provider={item.provider} />,
            count: item.accounts.length,
          }))}
        />
      )}

      {error && (
        <ResourceError message={error} status={errorStatus} onRetry={() => void refresh()} />
      )}

      {loading && !data ? (
        <div className={styles.skeletons} aria-busy="true" aria-label={t('common.loading')}>
          <Skeleton height={120} rounded={12} />
          <Skeleton height={320} rounded={12} />
        </div>
      ) : pool ? (
        pool.accounts.length === 0 ? (
          <Panel>
            <Empty
              title={t('tpr.router.no_accounts_title')}
              description={t('tpr.router.no_accounts_description')}
              action={
                <Link to="/accounts?add=1">
                  <Button variant="secondary">{t('tpr.common.add_account')}</Button>
                </Link>
              }
            />
          </Panel>
        ) : (
          <PoolControls key={pool.provider} pool={pool} busy={busy} act={act} />
        )
      ) : null}

      <Collapsible
        label={t('tpr.router.advanced')}
        hint={t('tpr.router.advanced_hint')}
        onToggle={(event) => setAdvancedOpen(event.currentTarget.open)}
      >
        {/* Upstream's priority board does its own loading, so it only mounts once opened. */}
        {advancedOpen ? <RoutingPage embedded /> : null}
      </Collapsible>
    </Page>
  );
}

function PoolControls({ pool, busy, act }: PoolSettingsProps) {
  const { t, i18n } = useTranslation();
  const locale = i18n.language;
  const now = useNow();
  const counts = sessionCounts(pool);
  const liveSessions = pool.sessions.filter((session) => session.state !== 'cold');
  const props = { pool, busy, act };
  return (
    <>
      {pool.lastError && (
        <Note tone="error">
          <PrivateText text={pool.lastError} />
        </Note>
      )}
      {pool.warnings.map((warning) => (
        <Note key={warning} tone="warn">
          <PrivateText text={warning} />
        </Note>
      ))}
      <div className={styles.accounts}>
        <AccountWindows collapsible {...props} now={now} />
      </div>
      <div className={styles.sections}>
        <Collapsible
          label={t('tpr.router.ranking_title')}
          hint={t('tpr.router.switch_below', { value: pool.settings.switch_threshold_percent })}
        >
          <RankingPanel {...props} />
        </Collapsible>
        <Collapsible
          label={t('tpr.router.windows_title')}
          hint={t('tpr.router.window_count', {
            count: pool.windows.filter((row) => row.state === 'running').length,
          })}
        >
          <WindowsPanel {...props} />
        </Collapsible>
        <Collapsible label={t('tpr.router.traffic_title')}>
          <TrafficPanel {...props} />
        </Collapsible>
        <Collapsible
          label={t('tpr.router.sessions_title')}
          hint={t('tpr.router.account_running', { count: counts.running })}
        >
          <p className={styles.quiet}>
            {[
              t('tpr.router.sessions_description', { running: counts.running, idle: counts.idle }),
              counts.cold > 0 ? t('tpr.router.sessions_cold', { count: counts.cold }) : '',
              pool.waiting > 0 ? t('tpr.router.waiting_count', { count: pool.waiting }) : '',
            ]
              .filter(Boolean)
              .join(' ')}
          </p>
          {liveSessions.length === 0 ? (
            <p className={styles.quiet}>{t('tpr.router.no_sessions')}</p>
          ) : (
            <ul className={styles.rows}>
              {liveSessions.slice(0, 8).map((session) => (
                <li key={session.id} className={styles.row}>
                  <Badge
                    tone={
                      session.state === 'busy'
                        ? 'good'
                        : session.state === 'warm'
                          ? 'info'
                          : 'neutral'
                    }
                  >
                    {t(`tpr.router.session_${session.state}`, { defaultValue: session.state })}
                  </Badge>
                  <span className={styles.rowMain}>
                    <AccountLabel pool={pool} id={session.account} />
                  </span>
                  <span className={styles.rowMeta}>
                    {t('tpr.router.session_requests', { count: session.requests })}
                    {session.lastSeenAt
                      ? ` · ${t('tpr.common.ago', { time: formatDuration(now - Date.parse(session.lastSeenAt)) })}`
                      : ''}
                  </span>
                </li>
              ))}
            </ul>
          )}
        </Collapsible>
        <Collapsible label={t('tpr.router.switches_title')}>
          {pool.history.length === 0 ? (
            <p className={styles.quiet}>{t('tpr.router.no_switches')}</p>
          ) : (
            <ul className={styles.rows}>
              {pool.history.slice(0, 8).map((entry, index) => (
                <li key={`${entry.at}-${index}`} className={styles.switchRow}>
                  <div className={styles.switchTop}>
                    <span className={styles.rowMain}>
                      {entry.from ? (
                        <>
                          <AccountLabel pool={pool} id={entry.from} /> →{' '}
                        </>
                      ) : null}
                      <AccountLabel pool={pool} id={entry.to} />
                    </span>
                    <span className={styles.rowMeta}>
                      {entry.at ? formatWhen(Date.parse(entry.at), locale) : ''}
                    </span>
                  </div>
                  <div className={styles.switchReason}>
                    <PrivateText text={entry.reason} />
                  </div>
                </li>
              ))}
            </ul>
          )}
        </Collapsible>
      </div>
    </>
  );
}
