import { useTranslation } from 'react-i18next';
import { SectionHeader } from '@/components/tpr/SectionHeader';
import { Empty, Page, Panel } from '@/components/tpr/Ui';
import { ThroughputChart } from '@/features/dashboard/components/ThroughputChart';
import { useDashboardOverview } from '@/features/dashboard/hooks/useDashboardOverview';
import { useHeaderRefresh } from '@/hooks/useHeaderRefresh';
import { formatPercent } from '@/utils/format';

export function TrafficPage() {
  const { t, i18n } = useTranslation();
  const { connected, traffic, refresh } = useDashboardOverview();
  useHeaderRefresh(refresh, connected);

  return (
    <Page>
      <SectionHeader section="reports" />
      <Panel
        title={t('tpr.dashboard.requests_sub', { minutes: traffic.windowMinutes || 200 })}
        description={t('tpr.dashboard.traffic_description')}
        actions={
          traffic.total > 0 &&
          t('tpr.usage.traffic_summary', {
            requests: traffic.total.toLocaleString(i18n.language),
            rate: traffic.successRate === null ? '—' : formatPercent(traffic.successRate),
          })
        }
      >
        {traffic.total === 0 ? (
          <Empty
            title={t('tpr.dashboard.traffic_empty')}
            description={t('tpr.dashboard.traffic_empty_hint')}
          />
        ) : (
          <ThroughputChart traffic={traffic} />
        )}
      </Panel>
    </Page>
  );
}
