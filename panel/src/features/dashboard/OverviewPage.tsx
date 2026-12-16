import { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Link } from 'react-router-dom';
import { IconChevronRight } from '@/components/ui/icons';
import { Button } from '@/components/ui/Button';
import { Select } from '@/components/ui/Select';
import { Skeleton } from '@/components/ui/Skeleton';
import { Empty, Page, Panel, ProviderIcon, ProviderName, ResourceError } from '@/components/tpr/Ui';
import { DAY_MS, HOUR_MS } from '@/features/quota/chart/chartModel';
import { EmailVisibility } from '@/features/tprRouter/EmailVisibility';
import { useRouterActions } from '@/features/tprRouter/useRouterActions';
import { AccountWindows } from '@/features/tprRouter/AccountWindows';
import { useHeaderRefresh } from '@/hooks/useHeaderRefresh';
import { useNow } from '@/hooks/useNow';
import { useTprResource } from '@/hooks/useTprResource';
import { tprApi, type QuotaWindow } from '@/services/api/tpr';
import { PoolOverview } from './PoolOverview';
import styles from './OverviewPage.module.scss';

const REFRESH_MS = 60_000;

function loadForecast(window: QuotaWindow) {
  const now = Date.now();
  const weekly = window === 'weekly';
  return tprApi.quotaPools({
    from: new Date(now - (weekly ? 3 * DAY_MS : 3 * HOUR_MS)).toISOString(),
    to: new Date(now + (weekly ? 7 * DAY_MS : 5 * HOUR_MS)).toISOString(),
    burn: '3h',
    window,
    future: 'same',
  });
}

export function OverviewPage() {
  const { t } = useTranslation();
  const tick = useNow();
  const [window, setWindow] = useState<QuotaWindow>('weekly');
  const pools = useTprResource(() => loadForecast('weekly'), [], { intervalMs: REFRESH_MS });
  // The weekly response includes both balances. Only fetch short-window history on demand.
  const session = useTprResource(() => loadForecast('session'), [], {
    intervalMs: REFRESH_MS,
    enabled: window === 'session',
  });
  const forecast = window === 'weekly' ? pools : session;
  const refreshQuota = () =>
    Promise.all([pools.refresh(), ...(window === 'session' ? [session.refresh()] : [])]);
  const router = useTprResource(() => tprApi.routerPools(1), [], { intervalMs: 15_000 });
  const { act, busy } = useRouterActions(() => Promise.all([router.refresh(), refreshQuota()]));
  useHeaderRefresh(async () => {
    await Promise.all([refreshQuota(), router.refresh()]);
  });

  const poolList = pools.data?.pools.filter((pool) => pool.accounts.length) ?? [];
  const now = pools.data?.now ? Date.parse(pools.data.now) : tick;
  // Quota history can be offline while routing is still available.
  const routerOnly = (router.data ?? []).filter(
    (item) => item.accounts.length && !poolList.some((pool) => pool.provider === item.provider)
  );
  const zeroAccounts =
    !pools.loading && !pools.error && poolList.length === 0 && routerOnly.length === 0;

  return (
    <Page>
      <header className={styles.header}>
        <h1>{t('tpr.dashboard.title')}</h1>
        {routerOnly.length > 0 && !poolList.length && <EmailVisibility />}
        {poolList.length > 0 && (
          <>
            <div className={styles.legend}>
              <Select
                value={window}
                onChange={(value) => setWindow(value === 'session' ? 'session' : 'weekly')}
                size="sm"
                fullWidth={false}
                ariaLabel={t('tpr.dashboard.window')}
                dropdownMinWidth={160}
                options={[
                  { value: 'weekly', label: t('tpr.dashboard.forecast') },
                  { value: 'session', label: t('tpr.dashboard.session_forecast') },
                ]}
              />
              <span>{t('tpr.quota.chart_recorded')}</span>
              <span>{t('tpr.quota.chart_projected')}</span>
            </div>
            <div className={styles.links}>
              <EmailVisibility />
              <Link className={styles.details} to="/quota">
                {t('tpr.dashboard.details')} <IconChevronRight size={15} />
              </Link>
            </div>
          </>
        )}
      </header>

      {pools.error && (
        <ResourceError
          message={pools.error}
          status={pools.errorStatus}
          onRetry={() => void pools.refresh()}
        />
      )}

      {window === 'session' && session.error && (
        <ResourceError
          message={session.error}
          status={session.errorStatus}
          onRetry={() => void session.refresh()}
        />
      )}

      {router.error && (
        <ResourceError
          message={router.error}
          status={router.errorStatus}
          onRetry={() => void router.refresh()}
        />
      )}

      {zeroAccounts ? (
        <Panel>
          <Empty
            title={t('tpr.dashboard.empty_title')}
            description={t('tpr.dashboard.empty_description')}
            action={
              <Link to="/quick-start">
                <Button>{t('tpr.dashboard.empty_action')}</Button>
              </Link>
            }
          />
        </Panel>
      ) : pools.loading && !pools.data ? (
        <div className={styles.pools}>
          <Skeleton height={450} rounded={12} />
          <Skeleton height={450} rounded={12} />
        </div>
      ) : (
        <div className={styles.pools}>
          {poolList.map((pool) => (
            <PoolOverview
              key={pool.provider}
              pool={pool}
              router={router.data?.find((item) => item.provider === pool.provider)}
              now={now}
              window={window}
              forecast={forecast.data ?? undefined}
              loading={forecast.loading || (!forecast.data && !forecast.error)}
              busy={busy}
              act={act}
            />
          ))}
          {routerOnly.map((pool) => (
            <article key={pool.provider} className={styles.pool}>
              <header className={styles.poolHead}>
                <h2>
                  <ProviderIcon provider={pool.provider} size={22} />
                  <ProviderName provider={pool.provider} />
                </h2>
              </header>
              <AccountWindows pool={pool} now={tick} busy={busy} act={act} />
            </article>
          ))}
        </div>
      )}
    </Page>
  );
}
