import type { TFunction } from 'i18next';
import { getTypeLabel } from '@/features/authFiles/constants';
import { HOUR_MS, formatDuration } from '@/features/quota/chart/chartModel';
import type { AccountUsage } from '@/services/api/tpr';

/** "$1,284", "$8.72", "$0.056": enough digits to compare, no more. */
export const formatUsd = (value: number, locale?: string): string => {
  const digits = value >= 10 || value === 0 ? 0 : value >= 1 ? 2 : 3;
  return new Intl.NumberFormat(locale, {
    style: 'currency',
    currency: 'USD',
    currencyDisplay: 'narrowSymbol',
    minimumFractionDigits: digits,
    maximumFractionDigits: digits,
  }).format(value);
};

export const formatMultiple = (value: number): string =>
  `${value >= 10 ? Math.round(value) : Number(value.toFixed(1))}x`;

/** An estimate shows only the digits it can back up: 53,574 reads as 54,000. */
export const roundEstimate = (value: number, digits = 2): number => {
  if (value <= 0) return 0;
  const unit = 10 ** Math.max(0, Math.floor(Math.log10(value)) + 1 - digits);
  return Math.round(value / unit) * unit;
};

/** A projection is not exact, so today's times are shown to ten minutes and later ones to the hour. */
export const formatAround = (at: number, now: number, locale?: string): string => {
  const soon = at - now < 12 * HOUR_MS;
  const step = soon ? 10 * 60_000 : HOUR_MS;
  return new Intl.DateTimeFormat(
    locale,
    soon ? { hour: 'numeric', minute: '2-digit' } : { weekday: 'long', hour: 'numeric' }
  ).format(Math.round(at / step) * step);
};

export const roughDuration = (ms: number): string =>
  formatDuration(
    ms < 6 * HOUR_MS ? Math.round(ms / 600_000) * 600_000 : Math.round(ms / HOUR_MS) * HOUR_MS
  );

/** The same number the Dashboard uses for an account. */
export const accountName = (t: TFunction, a: AccountUsage): string =>
  a.number
    ? `${getTypeLabel(t, a.provider)} ${a.number}`
    : t('tpr.account_usage.removed', { provider: getTypeLabel(t, a.provider) });
