import { useTranslation } from 'react-i18next';
import { maskEmails } from '@/components/tpr/emailText';
import { usePrivacyStore } from '@/stores';

export function useAccountName() {
  const { t } = useTranslation();
  const showEmails = usePrivacyStore((state) => state.showEmails);
  // Use the same position in the router's account list in the summary, chooser and rows.
  // The forecast can list the same accounts in a different order.
  return (account: { email: string; label: string }, index: number) => {
    const name = account.email || account.label;
    if (!name || (!showEmails && (account.email || name !== maskEmails(name)))) {
      return t('tpr.router.numbered_account', { number: index + 1 });
    }
    return name;
  };
}
