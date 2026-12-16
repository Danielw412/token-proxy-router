import { useTranslation } from 'react-i18next';
import { Skeleton } from '@/components/ui/Skeleton';
import { ProviderIcon, ProviderName } from '@/components/tpr/Ui';
import { IconAlertTriangle, IconCheckCircle2 } from '@/components/ui/icons';
import { PoolChart } from '@/features/quota/chart/PoolChart';
import {
  formatBurn,
  formatDuration,
  formatPercentValue,
  formatShortDate,
} from '@/features/quota/chart/chartModel';
import { providerColor } from '@/features/quota/providerColor';
import { AccountWindows } from '@/features/tprRouter/AccountWindows';
import type { QuotaPool, QuotaPoolsResponse, QuotaWindow, RouterPool } from '@/services/api/tpr';
import styles from './OverviewPage.module.scss';

function Pace({
  pool,
  now,
  to,
  weekly,
}: {
  pool: QuotaPool;
  now: number;
  to: number;
  weekly: boolean;
}) {
  const { t, i18n } = useTranslation();
  const empty = pool.poolEmptyAt ? Date.parse(pool.poolEmptyAt) : NaN;
  if (pool.remainingPercent <= 0 || (empty <= to && Number.isFinite(empty))) {
    return (
      <span className={styles.risk}>
        <IconAlertTriangle size={15} />
        {pool.remainingPercent <= 0 || empty <= now
          ? t(weekly ? 'tpr.dashboard.empty_now' : 'tpr.dashboard.short_empty')
          : t('tpr.dashboard.empties_in', { time: formatDuration(empty - now) })}
      </span>
    );
  }
  // No empty event can also mean there was too little data to estimate a rate.
  if (
    pool.projected.length < 2 ||
    pool.recorded.filter((point) => point.percent !== null).length < 2
  ) {
    return <span>{t('tpr.dashboard.learning')}</span>;
  }
  if (pool.burnPerHour === 0) return <span>{t('tpr.dashboard.idle')}</span>;
  return (
    <span className={styles.good}>
      <IconCheckCircle2 size={15} />
      {t('tpr.dashboard.on_pace', {
        date: weekly
          ? formatShortDate(to, i18n.language)
          : new Intl.DateTimeFormat(i18n.language, { hour: 'numeric', minute: '2-digit' }).format(
              to
            ),
      })}
    </span>
  );
}

function Balance({
  label,
  remaining,
  capacity,
}: {
  label: string;
  remaining: number;
  capacity: number;
}) {
  const { t } = useTranslation();
  return (
    <div className={styles.balance}>
      <span>{label}</span>
      <div>
        <strong>{capacity > 0 ? formatPercentValue(remaining) : '—'}</strong>
        {capacity > 0 && t('tpr.quota.of_capacity', { capacity: formatPercentValue(capacity) })}
      </div>
    </div>
  );
}

export function PoolOverview({
  pool,
  router,
  now,
  window,
  forecast,
  loading,
  act,
  busy,
}: {
  pool: QuotaPool;
  router?: RouterPool;
  now: number;
  window: QuotaWindow;
  forecast?: QuotaPoolsResponse;
  loading: boolean;
  act: (action: () => Promise<unknown>, success?: string) => Promise<void>;
  busy: boolean;
}) {
  const { t } = useTranslation();
  const provider = pool.provider;
  const weekly = window === 'weekly';
  const series = forecast?.pools.find((item) => item.provider === provider);
  const from = Date.parse(forecast?.from ?? '');
  const to = Date.parse(forecast?.to ?? '');
  const at = forecast?.now ? Date.parse(forecast.now) : now;
  const ready =
    series && series.capacityPercent > 0 && Number.isFinite(from) && Number.isFinite(to) && to > at;
  return (
    <article className={styles.pool}>
      <div className={styles.forecast}>
        <header className={styles.poolHead}>
          <h2>
            <ProviderIcon provider={provider} size={22} />
            <ProviderName provider={provider} />
          </h2>
          {ready && <Pace pool={series} now={at} to={to} weekly={weekly} />}
        </header>
        <div className={styles.figures} title={pool.weightNote || undefined}>
          <Balance
            label={t('tpr.dashboard.weekly_left')}
            remaining={pool.remainingPercent}
            capacity={pool.capacityPercent}
          />
          <Balance
            label={t('tpr.dashboard.short_left')}
            remaining={pool.fiveHourRemainingPercent}
            capacity={pool.fiveHourCapacityPercent}
          />
        </div>
        {ready ? (
          <>
            <PoolChart
              compact
              pool={series}
              title={provider === 'claude' ? 'Claude' : 'Codex'}
              color={providerColor(provider)}
              now={at}
              from={from}
              to={to}
              mode="remaining"
              burnHours={3}
              futureMultiplier={1}
            />
            <div className={styles.chartFooter}>
              <span>
                {t('tpr.quota.burn_last', { window: '3h' })}{' '}
                <b>{series.capacityPercent ? formatBurn(series.burnPerHour) : '—'}</b>
              </span>
              {series.nextReset && (
                <span>
                  {t(weekly ? 'tpr.dashboard.weekly_reset' : 'tpr.dashboard.short_reset')}{' '}
                  <b>{formatDuration(Date.parse(series.nextReset.at) - at)}</b>
                </span>
              )}
            </div>
          </>
        ) : loading ? (
          <Skeleton height={190} rounded={8} />
        ) : (
          <p className={styles.missing}>{t('tpr.router.state_unknown')}</p>
        )}
      </div>
      <AccountWindows pool={router} quota={pool} now={now} busy={busy} act={act} />
    </article>
  );
}
