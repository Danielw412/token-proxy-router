import { useTranslation } from 'react-i18next';
import { Link } from 'react-router-dom';
import { IconAlertTriangle } from '@/components/ui/icons';
import type { AccountUsage } from '@/services/api/tpr';
import { byUrgency, firstToRunOut, isLow, relief } from './accountUsageModel';
import { accountName, formatAround, roughDuration } from './usageFormat';
import styles from './AccountUsagePage.module.scss';

/** The one thing that needs attention, with what to do about it. Nothing when all is well. */
export function UsageAlert({ accounts, now }: { accounts: AccountUsage[]; now: number }) {
  const { t, i18n } = useTranslation();
  const first = firstToRunOut(accounts);
  const low = byUrgency(accounts).find((a) => isLow(a.session) || isLow(a.weekly));
  const help = first && relief(accounts, first.account, first.window);
  const around = (at: number) => formatAround(at, now, i18n.language);
  const reset = first && Date.parse(first.account[first.window]?.resetAt ?? '');

  const title = first
    ? t('tpr.account_usage.runs_out_title', {
        account: accountName(t, first.account),
        limit: t(`tpr.account_usage.limit_${first.window}`),
        when: around(first.at),
        gap: reset ? roughDuration(reset - first.at) : '',
      })
    : low
      ? t('tpr.account_usage.low_title', { account: accountName(t, low) })
      : '';
  const detail = help
    ? t(`tpr.account_usage.${help.enough ? 'move_enough' : 'move_some'}`, {
        to: accountName(t, help.target),
      })
    : '';

  if (!title) return null;
  return (
    <div className={styles.alert} data-short={first ? true : undefined}>
      <IconAlertTriangle size={16} aria-hidden="true" />
      <p>
        <strong>{title}</strong> {detail}
      </p>
      <Link to="/routing" className="btn btn-secondary btn-sm">
        {t('tpr.account_usage.change_route')}
      </Link>
    </div>
  );
}
