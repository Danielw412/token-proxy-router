import { useEffect, useId, useState, type ReactNode } from 'react';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/Button';
import { Select } from '@/components/ui/Select';
import { ToggleSwitch } from '@/components/ui/ToggleSwitch';
import { formatDuration, formatWhen } from '@/features/quota/chart/chartModel';
import { tprApi, type RouterPool } from '@/services/api/tpr';
import { useAccountName } from './useAccountName';
import styles from './PoolSettings.module.scss';

export interface PoolSettingsProps {
  pool: RouterPool;
  busy: boolean;
  act: (action: () => Promise<unknown>, success?: string) => Promise<void>;
}

function FieldRow({
  label,
  hint,
  hintId,
  children,
}: {
  label: ReactNode;
  hint?: ReactNode;
  hintId?: string;
  children: ReactNode;
}) {
  return (
    <div className={styles.field}>
      <div className={styles.fieldText}>
        <div className={styles.fieldLabel}>{label}</div>
        {hint ? (
          <div className={styles.fieldHint} id={hintId}>
            {hint}
          </div>
        ) : null}
      </div>
      <div className={styles.fieldControl}>{children}</div>
    </div>
  );
}

export function RankingPanel({ pool, busy, act }: PoolSettingsProps) {
  const { t } = useTranslation();
  const provider = pool.provider;
  const strategy = pool.settings.strategy || 'balanced';
  const savedThreshold = String(pool.settings.switch_threshold_percent);
  const [threshold, setThreshold] = useState(savedThreshold);

  useEffect(() => {
    setThreshold(savedThreshold);
  }, [savedThreshold, provider]);

  return (
    <div className={styles.section}>
      <FieldRow
        label={t('tpr.router.ranking_label')}
        hint={t(`tpr.router.strategy_${strategy.replace('-', '_')}_hint`, { defaultValue: '' })}
      >
        <div className={styles.select}>
          <Select
            value={strategy}
            size="sm"
            ariaLabel={t('tpr.router.ranking_label')}
            disabled={busy}
            onChange={(value) =>
              // rank_by would override a preset, so it is cleared along with the change.
              void act(() => tprApi.routerPatchSettings(provider, { strategy: value, rank_by: [] }))
            }
            options={[
              { value: 'balanced', label: t('tpr.router.strategy_balanced') },
              { value: 'most-remaining', label: t('tpr.router.strategy_most_remaining') },
              { value: 'soonest-reset', label: t('tpr.router.strategy_soonest_reset') },
              { value: 'priority', label: t('tpr.router.strategy_priority') },
            ]}
          />
        </div>
      </FieldRow>
      <FieldRow label={t('tpr.router.threshold_label')} hint={t('tpr.router.threshold_hint')}>
        <label className={styles.inline}>
          <input
            className={`input ${styles.number}`}
            type="number"
            min={0}
            max={90}
            value={threshold}
            aria-label={t('tpr.router.threshold_label')}
            onChange={(event) => setThreshold(event.target.value)}
          />
          <span>%</span>
        </label>
        <Button
          variant="secondary"
          size="sm"
          disabled={busy || threshold === savedThreshold}
          onClick={() =>
            void act(() =>
              tprApi.routerPatchSettings(provider, {
                switch_threshold_percent: Number(threshold) || 0,
              })
            )
          }
        >
          {t('common.save')}
        </Button>
      </FieldRow>
    </div>
  );
}

export function TrafficPanel({ pool, busy, act }: PoolSettingsProps) {
  const { t } = useTranslation();
  const provider = pool.provider;
  const autoLead = pool.settings.auto_use_expiring_resets;
  const [autoResume, setAutoResume] = useState('20');
  const [slowdown, setSlowdown] = useState(String(pool.slowdownSeconds || 30));
  const savedLead = String(pool.settings.expiring_reset_lead_minutes);
  const [lead, setLead] = useState(savedLead);

  useEffect(() => {
    setSlowdown(String(pool.slowdownSeconds || 30));
  }, [pool.slowdownSeconds, provider]);

  useEffect(() => {
    setLead(savedLead);
  }, [savedLead, provider]);

  return (
    <div className={styles.section}>
      <FieldRow label={t('tpr.router.pause_label')} hint={t('tpr.router.pause_hint')}>
        <label className={styles.inline}>
          <span>{t('tpr.router.auto_resume')}</span>
          <input
            className={`input ${styles.number}`}
            type="number"
            min={0}
            max={24}
            value={autoResume}
            disabled={Boolean(pool.pause)}
            aria-label={t('tpr.router.auto_resume')}
            onChange={(event) => setAutoResume(event.target.value)}
          />
          <span>{t('tpr.router.minutes_short')}</span>
        </label>
        {pool.pause ? (
          <Button
            variant="secondary"
            size="sm"
            disabled={busy}
            onClick={() => void act(() => tprApi.routerResume(provider))}
          >
            {t('tpr.router.resume')}
          </Button>
        ) : (
          <Button
            variant="secondary"
            size="sm"
            disabled={busy}
            onClick={() =>
              void act(() =>
                tprApi.routerPause(provider, {
                  minutes: 0,
                  auto_resume_minutes: Number(autoResume) || 0,
                })
              )
            }
          >
            {t('tpr.router.pause')}
          </Button>
        )}
      </FieldRow>
      <FieldRow
        label={t('tpr.router.slowdown_label')}
        hint={
          pool.slowdownSeconds > 0
            ? t('tpr.router.slowdown_on', { seconds: pool.slowdownSeconds })
            : t('tpr.router.slowdown_hint')
        }
      >
        <label className={styles.inline}>
          <input
            className={`input ${styles.number}`}
            type="number"
            min={0}
            max={240}
            value={slowdown}
            disabled={pool.slowdownSeconds > 0}
            aria-label={t('tpr.router.slowdown_label')}
            onChange={(event) => setSlowdown(event.target.value)}
          />
          <span>{t('tpr.router.seconds_short')}</span>
        </label>
        {pool.slowdownSeconds > 0 ? (
          <Button
            variant="secondary"
            size="sm"
            disabled={busy}
            onClick={() => void act(() => tprApi.routerSlowdown(provider, 0))}
          >
            {t('tpr.router.slowdown_off')}
          </Button>
        ) : (
          <Button
            variant="secondary"
            size="sm"
            disabled={busy}
            onClick={() => void act(() => tprApi.routerSlowdown(provider, Number(slowdown) || 0))}
          >
            {t('tpr.router.slowdown_apply')}
          </Button>
        )}
      </FieldRow>
      <FieldRow
        label={t('tpr.router.banked_resets_label')}
        hint={t('tpr.router.banked_resets_hint')}
      >
        <ToggleSwitch
          label={t('tpr.router.banked_resets_toggle')}
          checked={autoLead}
          disabled={busy}
          onChange={(value) =>
            void act(() =>
              tprApi.routerPatchSettings(provider, { auto_use_expiring_resets: value })
            )
          }
        />
        <label className={styles.inline}>
          <input
            className={`input ${styles.number}`}
            type="number"
            min={5}
            max={1440}
            value={lead}
            disabled={!autoLead}
            aria-label={t('tpr.router.banked_resets_lead')}
            onChange={(event) => setLead(event.target.value)}
          />
          <span>{t('tpr.router.banked_resets_lead_suffix')}</span>
        </label>
        <Button
          variant="secondary"
          size="sm"
          disabled={busy || !autoLead || lead === savedLead}
          onClick={() =>
            void act(() =>
              tprApi.routerPatchSettings(provider, {
                expiring_reset_lead_minutes: Number(lead) || 30,
              })
            )
          }
        >
          {t('common.save')}
        </Button>
      </FieldRow>
    </div>
  );
}

export function WindowsPanel({ pool, busy, act }: PoolSettingsProps) {
  const { t, i18n } = useTranslation();
  const locale = i18n.language;
  const provider = pool.provider;
  const nameFor = useAccountName();
  const staggerHintId = useId();
  const [account, setAccount] = useState('');
  const [when, setWhen] = useState('');
  const [daily, setDaily] = useState(false);
  // A choice made in another pool, or for an account since removed, falls back to the first row.
  const scheduleAccount = pool.windows.some((row) => row.account === account)
    ? account
    : (pool.windows[0]?.account ?? '');
  const staggered = pool.staggerAccounts > 1;

  const accountOptions = pool.windows.map((row, index) => {
    const accountIndex = pool.accounts.findIndex((entry) => entry.id === row.account);
    const item = pool.accounts[accountIndex];
    return {
      value: row.account,
      label: item ? nameFor(item, accountIndex) : nameFor({ email: '', label: row.label }, index),
    };
  });

  const schedule = async () => {
    if (!when || !scheduleAccount) return;
    const at = new Date(when);
    if (Number.isNaN(at.getTime())) return;
    // act reports failures itself and never throws, so success is recorded inside the action.
    let saved = false;
    await act(async () => {
      await tprApi.routerScheduleWindow(provider, {
        account: scheduleAccount,
        at: at.toISOString(),
        daily,
      });
      saved = true;
    });
    if (saved) setWhen('');
  };

  return (
    <div className={styles.section}>
      <div className={styles.lead}>
        <p className={styles.leadText}>
          {t('tpr.router.windows_description')}
          {staggered
            ? ` ${t('tpr.router.stagger_active', {
                every: formatDuration(pool.staggerMinutes * 60_000),
                count: pool.staggerAccounts,
              })}`
            : ''}
        </p>
        <Button
          variant="secondary"
          size="sm"
          disabled={busy || pool.windows.length === 0}
          onClick={() =>
            void act(
              () =>
                tprApi.routerStartWindows(provider, {
                  delay_minutes: 0,
                  stagger_minutes: 0,
                  account: '',
                }),
              t('tpr.router.windows_started')
            )
          }
        >
          {t('tpr.router.start_all')}
        </Button>
      </div>

      <FieldRow label={t('tpr.router.auto_start')}>
        <ToggleSwitch
          ariaLabel={t('tpr.router.auto_start')}
          checked={pool.settings.auto_start_windows}
          disabled={busy}
          onChange={(value) =>
            void act(() => tprApi.routerPatchSettings(provider, { auto_start_windows: value }))
          }
        />
      </FieldRow>
      <FieldRow
        label={t('tpr.router.stagger')}
        hint={t('tpr.router.stagger_hint')}
        hintId={staggerHintId}
      >
        <ToggleSwitch
          ariaLabel={t('tpr.router.stagger')}
          ariaDescribedBy={staggerHintId}
          checked={pool.settings.stagger_windows}
          disabled={busy || !pool.settings.auto_start_windows}
          onChange={(value) =>
            void act(() => tprApi.routerPatchSettings(provider, { stagger_windows: value }))
          }
        />
      </FieldRow>

      {pool.windows.length > 0 ? (
        <ul className={styles.windows}>
          {pool.windows.map((row, index) => {
            const plan = row.plans[0];
            const resetAt = row.state === 'running' ? row.resetAt : null;
            const state = resetAt ? 'running' : row.state === 'idle' ? 'idle' : 'unknown';
            return (
              <li key={row.account} className={styles.windowRow}>
                <span className={styles.windowAccount}>{accountOptions[index].label}</span>
                <span className={styles.windowState} data-state={state}>
                  {resetAt
                    ? t('tpr.router.window_running', {
                        when: formatWhen(Date.parse(resetAt), locale),
                      })
                    : state === 'idle'
                      ? t('tpr.router.window_idle')
                      : t('tpr.router.window_unknown')}
                </span>
                <span className={styles.windowNext}>
                  {plan
                    ? t(plan.daily ? 'tpr.router.next_start_daily' : 'tpr.router.next_start', {
                        when: formatWhen(Date.parse(plan.at), locale),
                      })
                    : row.autoStartAt
                      ? t('tpr.router.next_auto', {
                          when: formatWhen(Date.parse(row.autoStartAt), locale),
                        })
                      : t('tpr.router.no_start')}
                </span>
                <span className={styles.windowActions}>
                  {plan ? (
                    <Button
                      variant="ghost"
                      size="sm"
                      disabled={busy}
                      onClick={() =>
                        void act(() => tprApi.routerCancelWindows(provider, { id: plan.id }))
                      }
                    >
                      {t('common.cancel')}
                    </Button>
                  ) : null}
                  <Button
                    variant="ghost"
                    size="sm"
                    disabled={busy || row.state === 'running'}
                    onClick={() =>
                      void act(() =>
                        tprApi.routerStartWindows(provider, {
                          delay_minutes: 0,
                          stagger_minutes: 0,
                          account: row.account,
                        })
                      )
                    }
                  >
                    {t('tpr.router.start')}
                  </Button>
                </span>
              </li>
            );
          })}
        </ul>
      ) : null}

      {pool.windows.length > 0 ? (
        <form
          className={styles.field}
          onSubmit={(event) => {
            event.preventDefault();
            void schedule();
          }}
        >
          <div className={styles.fieldText}>
            <div className={styles.fieldLabel}>{t('tpr.router.schedule_label')}</div>
          </div>
          <div className={styles.fieldControl}>
            <div className={styles.accountSelect}>
              <Select
                value={scheduleAccount}
                size="sm"
                ariaLabel={t('tpr.router.schedule_account')}
                dropdownMinWidth={320}
                onChange={setAccount}
                options={accountOptions}
              />
            </div>
            <input
              className={`input ${styles.when}`}
              type="datetime-local"
              value={when}
              aria-label={t('tpr.router.schedule_time')}
              onChange={(event) => setWhen(event.target.value)}
            />
            <label className={styles.inline}>
              <input
                type="checkbox"
                checked={daily}
                onChange={(event) => setDaily(event.target.checked)}
              />
              <span>{t('tpr.router.schedule_daily')}</span>
            </label>
            <Button
              variant="secondary"
              size="sm"
              type="submit"
              disabled={busy || !when || !scheduleAccount}
            >
              {t('tpr.router.schedule')}
            </Button>
          </div>
        </form>
      ) : null}
    </div>
  );
}
