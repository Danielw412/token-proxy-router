import { useTranslation } from 'react-i18next';
import { IconTimer } from '@/components/ui/icons';
import { QuotaBar } from '@/components/tpr/Ui';
import { formatDuration, formatPercentValue, formatWhen } from './chart/chartModel';
import styles from './WindowMeter.module.scss';

interface WindowMeterProps {
  label: string;
  remaining: number | null;
  resetAt: string | null;
  now: number;
  color: string;
  minimum?: number;
  estimated?: boolean;
}

export function WindowMeter({
  label,
  remaining,
  resetAt,
  now,
  color,
  minimum,
  estimated,
}: WindowMeterProps) {
  const { t, i18n } = useTranslation();
  const reset = resetAt ? Date.parse(resetAt) : Number.NaN;
  const resets = Number.isFinite(reset)
    ? t('tpr.quota.resets', { when: formatWhen(reset, i18n.language) })
    : undefined;
  const reserve = minimum ? t('tpr.router.minimum', { value: minimum }) : undefined;
  return (
    <div className={styles.meter} title={[resets, reserve].filter(Boolean).join(', ')}>
      <div className={styles.reading}>
        <strong data-low={(remaining !== null && remaining <= 10) || undefined}>
          {remaining === null ? '—' : (estimated ? '≈' : '') + formatPercentValue(remaining)}
        </strong>
        {resets && (
          <time dateTime={resetAt ?? undefined} aria-label={resets}>
            <IconTimer size={12} aria-hidden="true" /> {formatDuration(reset - now)}
          </time>
        )}
      </div>
      <div className={styles.track}>
        <QuotaBar value={remaining} color={color} label={label} />
        {minimum ? (
          <span
            className={styles.minimum}
            style={{ left: minimum + '%' }}
            role="img"
            aria-label={reserve}
          />
        ) : null}
      </div>
    </div>
  );
}
