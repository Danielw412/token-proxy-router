import { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { useNotificationStore } from '@/stores';
import { getErrorMessage } from '@/utils/helpers';

export function useRouterActions(refresh: () => Promise<unknown>) {
  const { t } = useTranslation();
  const [busy, setBusy] = useState(false);
  const showNotification = useNotificationStore((state) => state.showNotification);

  const act = async (action: () => Promise<unknown>, success?: string) => {
    setBusy(true);
    try {
      await action();
      if (success) showNotification(success, 'success');
      await refresh();
    } catch (err) {
      showNotification(getErrorMessage(err, t('common.unknown_error')), 'error');
    } finally {
      setBusy(false);
    }
  };

  return { busy, act };
}
