import { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { SectionHeader } from '@/components/tpr/SectionHeader';
import { Empty, Page, Panel, ResourceError, Segmented } from '@/components/tpr/Ui';
import { Skeleton } from '@/components/ui/Skeleton';
import { DAY_MS, HOUR_MS } from '@/features/quota/chart/chartModel';
import { useHeaderRefresh } from '@/hooks/useHeaderRefresh';
import { useLocalStorage } from '@/hooks/useLocalStorage';
import { useTprResource } from '@/hooks/useTprResource';
import { tprApi, type AccountUsageReport, type QuotaWindow } from '@/services/api/tpr';
import { measures, modelTones, predictLeft, slotStart, type Measure } from './accountUsageModel';
import { UsageAlert } from './UsageAlert';
import { UsageHistory } from './UsageHistory';
import { UsageLeft } from './UsageLeft';
import styles from './AccountUsagePage.module.scss';

/** Long enough to have used most levels, short enough to follow a change of limits. */
const LEARN_DAYS = 14;
/** The public price lists behind API value. */
const sources = [
  ['Claude', 'https://platform.claude.com/docs/en/about-claude/pricing'],
  ['OpenAI', 'https://developers.openai.com/api/docs/pricing'],
];
const ranges = ['1', '7', '30', 'all'] as const;
export type Range = (typeof ranges)[number];

export interface Loaded {
  report: AccountUsageReport;
  range: Range | 'learn';
  from: number;
  to: number;
  offset: number;
}

async function load(range: Range | 'learn'): Promise<Loaded> {
  const to = Date.now();
  const offset = -new Date(to).getTimezoneOffset() * 60_000;
  const days = range === 'learn' ? LEARN_DAYS : Number(range);
  // Whole columns only: a part of the first day would look like a quiet day.
  const from =
    days === 1
      ? slotStart(to, HOUR_MS, offset) - 23 * HOUR_MS
      : slotStart(to, DAY_MS, offset) - (days - 1) * DAY_MS;
  const report = await tprApi.usageAccounts({
    from: range === 'all' ? 'first' : new Date(from).toISOString(),
    to: new Date(to).toISOString(),
    // Hours show what an hour of work usually uses.
    bucket: days === 1 || range === 'learn' ? 'hour' : 'day',
    offset: offset / 60_000,
    // History needs no limits, and leaving them out keeps a lifetime quick to read.
    quota: range === 'learn' ? 1 : 0,
  });
  return {
    report,
    range,
    from: range === 'all' ? Date.parse(report.from) || to : from,
    to,
    offset,
  };
}

export function AccountUsagePage() {
  const { t } = useTranslation();
  const [window, setWindow] = useState<QuotaWindow>('session');
  const [stored, setMeasure] = useLocalStorage<Measure>('tpr-usage-measure', 'time');
  const measure = measures.includes(stored) ? stored : 'time';
  const [range, setRange] = useState<Range>('7');
  const now = useTprResource(() => load('learn'), [], { intervalMs: 60_000 });
  const past = useTprResource(() => load(range), [range], {
    intervalMs: range === 'all' ? 10 * 60_000 : 60_000,
  });
  const refresh = async () => {
    await Promise.all([now.refresh(), past.refresh()]);
  };
  useHeaderRefresh(refresh);
  const error = now.error || past.error;

  return (
    <Page>
      <SectionHeader
        section="reports"
        actions={
          <>
            <Segmented<Measure>
              ariaLabel={t('tpr.account_usage.measure')}
              value={measure}
              onChange={setMeasure}
              options={measures.map((value) => ({
                value,
                label: t(`tpr.account_usage.measure_${value}`),
              }))}
            />
            <Segmented<QuotaWindow>
              ariaLabel={t('tpr.account_usage.window')}
              value={window}
              onChange={setWindow}
              options={[
                { value: 'session', label: t('tpr.account_usage.this_session') },
                { value: 'weekly', label: t('tpr.account_usage.this_week') },
              ]}
            />
          </>
        }
      />
      {error && (
        <ResourceError
          message={error}
          status={now.errorStatus ?? past.errorStatus}
          onRetry={() => void refresh()}
        />
      )}
      {now.loading && !now.data ? (
        <Skeleton height={420} rounded={12} />
      ) : now.data && !now.data.report.accounts.length ? (
        <Panel>
          <Empty title={t('tpr.usage.empty_title')} description={t('tpr.account_usage.empty')} />
        </Panel>
      ) : (
        now.data && (
          <AccountUsageView
            now={now.data}
            past={past.data}
            window={window}
            measure={measure}
            onMeasure={setMeasure}
            busy={past.data !== null && past.data.range !== range}
            range={
              <Segmented<Range>
                ariaLabel={t('tpr.usage.range')}
                value={range}
                onChange={setRange}
                options={ranges.map((value) => ({
                  value,
                  label: t(`tpr.account_usage.range_${value}`),
                }))}
              />
            }
          />
        )
      )}
    </Page>
  );
}

export function AccountUsageView({
  now,
  past,
  window,
  measure,
  onMeasure,
  range,
  busy = false,
}: {
  now: Loaded;
  past: Loaded | null;
  window: QuotaWindow;
  measure: Measure;
  onMeasure: (value: Measure) => void;
  range?: React.ReactNode;
  busy?: boolean;
}) {
  const { t, i18n } = useTranslation();
  const { accounts, benchmarks, pricesAsOf } = now.report;
  const priced = Date.parse(pricesAsOf);
  return (
    <div className={styles.report}>
      <UsageAlert accounts={accounts.filter((a) => a.usable)} now={now.to} />
      <div className={styles.cards}>
        {predictLeft(accounts, benchmarks, window, now.to).map((left) => (
          <UsageLeft
            key={left.provider + window}
            left={left}
            window={window}
            now={now.to}
            measure={measure}
            onMeasure={() => onMeasure(measures[(measures.indexOf(measure) + 1) % measures.length])}
          />
        ))}
      </div>
      {past && (
        <UsageHistory
          data={past}
          measure={measure}
          tones={modelTones([...past.report.accounts, ...accounts])}
          range={range}
          busy={busy}
        />
      )}
      <details className={styles.method}>
        <summary>{t('tpr.account_usage.method')}</summary>
        <ul>
          {(['left', 'pace', 'value', 'tracking'] as const).map((key) => (
            <li key={key}>
              {t(`tpr.account_usage.method_${key}`, {
                days: LEARN_DAYS,
                date: Number.isNaN(priced)
                  ? pricesAsOf
                  : new Intl.DateTimeFormat(i18n.language, {
                      dateStyle: 'medium',
                      timeZone: 'UTC',
                    }).format(priced),
              })}
              {key === 'value' &&
                sources.map(([name, url]) => (
                  <span key={url}>
                    {' '}
                    <a href={url} target="_blank" rel="noreferrer">
                      {name}
                    </a>
                  </span>
                ))}
            </li>
          ))}
        </ul>
      </details>
    </div>
  );
}
