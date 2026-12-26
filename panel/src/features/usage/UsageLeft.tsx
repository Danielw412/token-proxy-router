import { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { PrivateText, ProviderIcon, ProviderName } from '@/components/tpr/Ui';
import { HOUR_MS, formatDuration, formatWhen } from '@/features/quota/chart/chartModel';
import { providerColor } from '@/features/quota/providerColor';
import type { AccountUsage, QuotaWindow } from '@/services/api/tpr';
import { formatCompactNumber } from '@/utils/format';
import {
  isLow,
  modelName,
  type LeftRow,
  type Measure,
  type ProviderLeft,
} from './accountUsageModel';
import { accountName, formatAround, formatUsd, roughDuration, roundEstimate } from './usageFormat';
import styles from './AccountUsagePage.module.scss';

/** Where the next reset sits on a level's bar. What reaches past it is spare. */
const RESET = 64;
const key = (row: LeftRow) => `${row.model}/${row.effort}/${row.tier}`;

/** One provider: what is left at the chosen level, how the other levels compare, and its accounts. */
export function UsageLeft({
  left,
  window,
  now,
  measure,
  onMeasure,
}: {
  left: ProviderLeft;
  window: QuotaWindow;
  now: number;
  measure: Measure;
  onMeasure: () => void;
}) {
  const { t, i18n } = useTranslation();
  const [chosen, setChosen] = useState('');
  const rows = left.models.flatMap((m) => m.rows);
  const row = rows.find((r) => key(r) === chosen) ?? left.main;
  const model = left.models.find((m) => m.model === row?.model);
  const { next } = left;
  const effort = (r: LeftRow) =>
    [
      r.effort || t('tpr.account_usage.default_effort'),
      r.tier !== 'default' && r.tier !== 'standard' && r.tier,
    ]
      .filter(Boolean)
      .join(' ');
  /** How far a level gets, with 1 being the next reset. */
  const reach = (r: LeftRow) =>
    next && r.lasts !== null ? (r.lasts * HOUR_MS) / (next.at - now) : null;
  const far = row && reach(row);
  const weekly = window === 'weekly' || left.weekOnly;
  // Past a whole window the exact figure means nothing: there is new quota long before.
  const full = weekly ? 7 * 24 : 5;
  const time = (r: LeftRow) =>
    r.lasts === null
      ? '—'
      : r.lasts >= full
        ? `${formatDuration(full * HOUR_MS)}+`
        : roughDuration(r.lasts * HOUR_MS);
  const amount = (r: LeftRow) =>
    measure === 'time'
      ? time(r)
      : measure === 'tokens'
        ? formatCompactNumber(roundEstimate(r.tokens))
        : r.value === null
          ? '—'
          : formatUsd(roundEstimate(r.value), i18n.language);
  const pace = t(left.usual ? 'tpr.account_usage.pace_usual' : 'tpr.account_usage.pace_current');

  return (
    <section
      className={styles.card}
      style={{ '--bar': providerColor(left.provider) } as React.CSSProperties}
    >
      <header>
        <h2>
          <ProviderIcon provider={left.provider} size={18} />
          <ProviderName provider={left.provider} />
        </h2>
        {left.models.length > 1 && (
          <div
            className={styles.models}
            role="radiogroup"
            aria-label={t('tpr.account_usage.col_model')}
          >
            {left.models.map((m) => (
              <button
                key={m.model}
                type="button"
                role="radio"
                aria-checked={m === model}
                onClick={() =>
                  // The same effort again when this model has it, otherwise the one used most.
                  setChosen(
                    key(
                      m.rows.find((r) => r.effort === row?.effort) ??
                        [...m.rows].sort((a, b) => b.cost - a.cost)[0]
                    )
                  )
                }
              >
                <PrivateText text={modelName(m.model)} />
              </button>
            ))}
          </div>
        )}
      </header>

      {row && model ? (
        <>
          <div className={styles.figure}>
            <button type="button" onClick={onMeasure} title={t('tpr.account_usage.next_measure')}>
              <strong>{amount(row)}</strong>
            </button>
            <p>
              {t(`tpr.account_usage.left_${measure}`, {
                level: `${modelName(row.model)} ${effort(row)}`,
              })}
            </p>
            {next && far !== null && far !== undefined && row.lasts !== null && (
              <p data-short={far < 1 || undefined}>
                {t(far < 1 ? 'tpr.account_usage.out_before' : 'tpr.account_usage.enough', {
                  pace,
                  gap: roughDuration(Math.abs(next.at - now - row.lasts * HOUR_MS)),
                  account: accountName(t, next.account),
                  limit: t(`tpr.account_usage.limit_${next.limit}`),
                  duration: formatDuration(next.at - now),
                })}
              </p>
            )}
          </div>
          <div
            className={styles.levels}
            role="radiogroup"
            aria-label={t('tpr.account_usage.levels')}
          >
            {model.rows.map((r) => {
              const at = reach(r);
              return (
                <button
                  key={key(r)}
                  type="button"
                  role="radio"
                  aria-checked={r === row}
                  onClick={() => setChosen(key(r))}
                  title={t('tpr.account_usage.based_on', {
                    hours: Math.max(1, Math.round(r.pastHours)).toLocaleString(i18n.language),
                  })}
                >
                  <span>{effort(r)}</span>
                  <span className={styles.lane} data-short={(at !== null && at < 1) || undefined}>
                    {at !== null && (
                      <>
                        <i style={{ width: `${Math.min(1, at) * RESET}%` }} />
                        <i
                          style={{
                            width: `${Math.min(100 - RESET, Math.max(0, at - 1) * RESET)}%`,
                          }}
                        />
                      </>
                    )}
                  </span>
                  <b>{amount(r)}</b>
                </button>
              );
            })}
            {next && far !== null && (
              <p style={{ '--reset': `${RESET}%` } as React.CSSProperties}>
                <span>
                  {t('tpr.account_usage.reset_mark', { duration: formatDuration(next.at - now) })}
                </span>
              </p>
            )}
          </div>
        </>
      ) : (
        <div className={styles.figure}>
          <strong>—</strong>
          <p>{t('tpr.account_usage.no_prediction')}</p>
        </div>
      )}

      <table className={styles.accounts}>
        <thead>
          <tr>
            <th scope="col">{t('tpr.account_usage.account')}</th>
            <th scope="col">{t('tpr.account_usage.name_session')}</th>
            <th scope="col">{t('tpr.account_usage.name_weekly')}</th>
          </tr>
        </thead>
        <tbody>
          {[...left.accounts, ...left.unknown, ...left.off]
            .sort((a, b) => (a.number || 1e9) - (b.number || 1e9))
            .map((a) => (
              <tr key={a.id}>
                <th scope="row" title={a.planName || a.plan} data-off={!a.usable || undefined}>
                  {accountName(t, a)}
                </th>
                <Limit limit={a.session} now={now} />
                <Limit limit={a.weekly} now={now} />
              </tr>
            ))}
        </tbody>
      </table>
      {(['unknown', 'off'] as const).map((why) =>
        row && left[why].length > 0 ? (
          <p key={why} className={styles.aside}>
            {t(`tpr.account_usage.not_counted_${why}`, {
              accounts: left[why].map((a) => accountName(t, a)).join(', '),
            })}
          </p>
        ) : null
      )}
    </section>
  );
}

/** What is left of one limit, and when it resets. Colour only when it needs attention. */
function Limit({ limit: w, now }: { limit: AccountUsage['weekly']; now: number }) {
  const { t, i18n } = useTranslation();
  if (!w || w.remaining === null) return <td data-none>{t('tpr.account_usage.no_limit')}</td>;
  const reset = w.resetAt ? Date.parse(w.resetAt) : null;
  const tone = w.emptyAt ? 'short' : isLow(w) ? 'low' : undefined;
  return (
    <td data-tone={tone}>
      <div
        title={[
          w.emptyAt &&
            t('tpr.account_usage.runs_out', {
              when: formatAround(Date.parse(w.emptyAt), now, i18n.language),
            }),
          reset !== null &&
            t('tpr.account_usage.resets_at', { when: formatWhen(reset, i18n.language) }),
        ]
          .filter(Boolean)
          .join('. ')}
      >
        <span>
          <i style={{ width: `${w.remaining}%` }} />
        </span>
        <b>{Math.round(w.remaining)}%</b>
        <time dateTime={w.resetAt ?? undefined}>
          {reset === null ? '' : formatDuration(reset - now).split(' ')[0]}
        </time>
      </div>
    </td>
  );
}
