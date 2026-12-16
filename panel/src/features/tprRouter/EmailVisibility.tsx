import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/Button';
import { IconEye, IconEyeOff } from '@/components/ui/icons';
import { usePrivacyStore } from '@/stores';

export function EmailVisibility() {
  const { t } = useTranslation();
  const show = usePrivacyStore((state) => state.showEmails);
  const setShow = usePrivacyStore((state) => state.setShowEmails);
  const label = t(show ? 'tpr.common.hide_emails' : 'tpr.common.show_emails');
  return (
    <Button
      variant="ghost"
      size="sm"
      aria-label={label}
      title={label}
      onClick={() => setShow(!show)}
    >
      {show ? <IconEyeOff size={16} /> : <IconEye size={16} />}
    </Button>
  );
}
