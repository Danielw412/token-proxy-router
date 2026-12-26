import { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Pills, PrivateText, ProviderIcon } from '@/components/tpr/Ui';
import { DAY_MS, HOUR_MS } from '@/features/quota/chart/chartModel';
import type { AccountUsage } from '@/services/api/tpr';
import { formatCompactNumber } from '@/utils/format';
import type { Loaded } from './AccountUsagePage';
import {
  OTHER,
  columns,
  foldSmall,
  mergeWorkloads,
  modelName,
  niceMax,
  periodValue,
  unitFor,
  type Measure,
} from './accountUsageModel';
import { accountName, formatMultiple, formatUsd } from './usageFormat';
import styles from './AccountUsagePage.module.scss';

const details = ['model', 'value', 'time', 'per_hour', 'tokens', 'cache'] as const;

/** Usage over time as one chart. The numbers behind it open on request. */
export function UsageHistory({
  data,
  measure,
  tones,
  range,
  busy,
}: {
  data: Loaded;
  measure: Measure;
  tones: Map<string, string>;
  range?: React.ReactNode;
  busy: boolean;
}) {
  const { t, i18n } = useTranslation();
  const [open, setOpen] = useState(false);
  const [chosen, setChosen] = useState('');
  const [picked, setPicked] = useState<string | null>(null);
  const [focus, setFocus] = useState<number | null>(null);
  const { from, to, offset } = data;
  const { accounts } = data.report;
  const id = (a: AccountUsage) => `${a.provider}/${a.id}`;
  const active = accounts.some((a) => id(a) === chosen) ? chosen : '';
  const shown = active ? accounts.filter((a) => id(a) === active) : accounts;
  const unit = unitFor(from, to);
  const { slots, models } = foldSmall(
    columns(shown, from, to, unit, offset),
    (model) => accounts.find((a) => a.workloads.some((w) => w.model === model))?.provider ?? ''
  );
  const rows = mergeWorkloads(shown);
  const total = rows.reduce((sum, r) => sum + (measure === 'tokens' ? r.total : r.cost), 0);
  const worth = periodValue(shown, from, to);
  const usd = (value: number) => formatUsd(value, i18n.language);
  // One model alone stands on the baseline, so its columns can be compared.
  const solo = picked !== null && models.includes(picked) ? picked : null;
  // Tokens or money. Past time says little next to either, so Time shows money here.
  const by = measure === 'tokens' ? 'tokens' : 'cost';
  const show = (value: number) => (by === 'tokens' ? formatCompactNumber(value) : usd(value));
  const amountOf = (s: (typeof slots)[number]) =>
    solo === null ? s[by] : (s.models.find((m) => m.model === solo)?.[by] ?? 0);
  const max = niceMax(Math.max(0, ...slots.map(amountOf)));
  const format = (options: Intl.DateTimeFormatOptions) =>
    new Intl.DateTimeFormat(i18n.language, options);
  const long = format(
    unit === 'hour'
      ? { hour: 'numeric' }
      : unit === 'month'
        ? { month: 'long', year: 'numeric' }
        : { weekday: unit === 'day' ? 'short' : undefined, month: 'short', day: 'numeric' }
  );
  const short = format(
    unit === 'hour'
      ? { hour: 'numeric' }
      : unit === 'month'
        ? { month: 'short', year: '2-digit' }
        : slots.length <= 7
          ? { weekday: 'short' }
          : { month: 'short', day: 'numeric' }
  );
  // The middle of the day, so a clock change never moves a label to the day before.
  const middle = (at: number) => (unit === 'hour' ? at : at + DAY_MS / 2);
  const name = (at: number) =>
    unit === 'week'
      ? t('tpr.account_usage.week_of', { date: long.format(middle(at)) })
      : long.format(middle(at));
  const label = (model: string) =>
    model === OTHER ? t('tpr.account_usage.other_models') : modelName(model);
  const tone = (model: string) => (model === OTHER ? 'var(--other-model)' : tones.get(model));
  const current = focus === null ? undefined : slots[focus];
  const every = Math.ceil(slots.length / 7);
  const digits = (n: number) =>
    n.toLocaleString(i18n.language, { maximumFractionDigits: n < 10 ? 1 : 0 });

  return (
    <section className={styles.card} data-busy={busy || undefined}>
      <header>
        <h2>{t('tpr.account_usage.history')}</h2>
        {range}
      </header>
      <div className={styles.figure}>
        <strong>{show(current ? amountOf(current) : total)}</strong>
        <p>
          {current
            ? name(current.at)
            : t(
                `tpr.account_usage.${by === 'tokens' ? 'tokens_since' : worth ? 'spent_worth' : 'spent_since'}`,
                {
                  date: format({
                    month: 'short',
                    day: 'numeric',
                    ...(to - from > 300 * DAY_MS ? { year: 'numeric' } : {}),
                  }).format(from),
                  multiple: worth ? formatMultiple(worth.multiple) : '',
                }
              )}
        </p>
      </div>

      <div className={styles.chart}>
        <div className={styles.scale} aria-hidden="true">
          <span>{show(max)}</span>
          <span>{show(0)}</span>
        </div>
        <div
          className={styles.columns}
          role="group"
          aria-label={t('tpr.account_usage.history')}
          onPointerLeave={() => setFocus(null)}
        >
          {slots.map((s, i) => (
            <button
              key={s.at}
              type="button"
              aria-label={[
                name(s.at),
                show(s[by]),
                ...s.models.map((m) => `${label(m.model)} ${show(m[by])}`),
              ].join(', ')}
              data-dim={(focus !== null && focus !== i) || undefined}
              tabIndex={i === (focus ?? slots.length - 1) ? 0 : -1}
              onPointerEnter={() => setFocus(i)}
              onFocus={() => setFocus(i)}
              onBlur={() => setFocus(null)}
              onKeyDown={(e) => {
                const next =
                  e.key === 'ArrowLeft'
                    ? e.currentTarget.previousElementSibling
                    : e.key === 'ArrowRight'
                      ? e.currentTarget.nextElementSibling
                      : null;
                if (!(next instanceof HTMLButtonElement)) return;
                e.preventDefault();
                next.focus();
              }}
            >
              <span className={styles.plot}>
                <span style={{ height: `${(100 * amountOf(s)) / max}%` }}>
                  {(solo === null ? models : [solo])
                    .map((model) => s.models.find((m) => m.model === model))
                    .map((m) =>
                      m && m[by] > 0 ? (
                        <i key={m.model} style={{ flexGrow: m[by], background: tone(m.model) }} />
                      ) : null
                    )}
                </span>
              </span>
              <em>
                {(slots.length - 1 - i) % every !== 0
                  ? ''
                  : unit === 'day' && i === slots.length - 1
                    ? t('tpr.account_usage.today_short')
                    : short.format(middle(s.at))}
              </em>
            </button>
          ))}
        </div>
      </div>

      <div className={styles.legend}>
        {models.map((model) => (
          <button
            key={model}
            type="button"
            aria-pressed={solo === model}
            data-dim={(solo !== null && solo !== model) || undefined}
            onClick={() => setPicked(solo === model ? null : model)}
          >
            <i style={{ background: tone(model) }} aria-hidden="true" />
            <PrivateText text={label(model)} />
            {current && <b>{show(current.models.find((m) => m.model === model)?.[by] ?? 0)}</b>}
          </button>
        ))}
        <button type="button" aria-expanded={open} onClick={() => setOpen(!open)}>
          {t(open ? 'tpr.account_usage.fewer' : 'tpr.account_usage.details')}
        </button>
      </div>

      {open && (
        <div className={styles.details}>
          {accounts.length > 1 && (
            <Pills
              ariaLabel={t('tpr.account_usage.account')}
              active={active}
              onChange={setChosen}
              options={[
                { id: '', label: t('tpr.account_usage.all') },
                ...accounts.map((a) => ({
                  id: id(a),
                  label: accountName(t, a),
                  icon: <ProviderIcon provider={a.provider} size={14} />,
                })),
              ]}
            />
          )}
          <table>
            <thead>
              <tr>
                {details.map((k) => (
                  <th key={k} scope="col">
                    {t(`tpr.account_usage.col_${k}`)}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {rows.map((r) => {
                const unpriced = r.unpriced > 0 && r.cost === 0;
                const prompt = r.input + r.read + r.created;
                const hours = r.durationMs / HOUR_MS;
                const cells = {
                  value: unpriced ? t('tpr.account_usage.no_price') : usd(r.cost),
                  time:
                    hours >= 0.05 ? t('tpr.account_usage.hours', { value: digits(hours) }) : '—',
                  per_hour: unpriced || hours < 0.05 ? '—' : usd(r.cost / hours),
                  tokens: formatCompactNumber(r.total),
                  cache: prompt > 0 ? `${Math.round((100 * r.read) / prompt)}%` : '—',
                };
                return (
                  <tr key={JSON.stringify([r.model, r.effort, r.tier])}>
                    <th scope="row">
                      <PrivateText text={modelName(r.model)} />{' '}
                      <span>
                        {r.effort}
                        {r.tier && r.tier !== 'default' && r.tier !== 'standard' && ` ${r.tier}`}
                      </span>
                    </th>
                    {details.slice(1).map((k) => (
                      <td key={k} data-label={t(`tpr.account_usage.col_${k}`)}>
                        {cells[k as keyof typeof cells]}
                      </td>
                    ))}
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}
