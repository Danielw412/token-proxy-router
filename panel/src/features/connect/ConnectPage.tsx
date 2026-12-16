import { SectionHeader } from '@/components/tpr/SectionHeader';
import { Page, Panel } from '@/components/tpr/Ui';
import { ConnectPanel } from './ConnectPanel';

export function ConnectPage() {
  return (
    <Page>
      <SectionHeader section="connect" />
      <Panel>
        <ConnectPanel />
      </Panel>
    </Page>
  );
}
