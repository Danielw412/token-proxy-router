import { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Link } from 'react-router-dom';
import { PrivateText, ProviderName } from '@/components/tpr/Ui';
import { Collapsible } from '@/components/ui/Collapsible';
import { Button } from '@/components/ui/Button';
import { IconEllipsis, IconSidebarRouting, IconSlidersHorizontal } from '@/components/ui/icons';
import { Modal } from '@/components/ui/Modal';
import { Select } from '@/components/ui/Select';
import { WindowMeter } from '@/features/quota/WindowMeter';
import { formatPercentValue, formatWhen } from '@/features/quota/chart/chartModel';
import { providerColor } from '@/features/quota/providerColor';
import {
  applyRoleChange,
  tprApi,
  type AccountRole,
  type QuotaPool,
  type RouterAccount,
  type RouterPool,
} from '@/services/api/tpr';
import { useAccountName } from './useAccountName';
import type { PoolSettingsProps } from './PoolSettings';
import styles from './AccountWindows.module.scss';

type Actions = Pick<PoolSettingsProps, 'busy' | 'act'>;
type Row = Pick<RouterAccount, 'id' | 'label' | 'email' | 'plan' | 'state' | 'short' | 'long'>;

function quotaRows(quota?: QuotaPool): Row[] {
  return (
    quota?.accounts.map((account) => ({
      ...account,
      state: account.status,
      short: {
        remaining: account.fiveHourRemainingPercent,
        resetAt: account.fiveHourResetAt,
        estimated: false,
      },
      long: { remaining: account.remainingPercent, resetAt: account.resetAt, estimated: false },
    })) ?? []
  );
}

function RouteChooser({
  pool,
  busy,
  act,
  close,
  dashboard,
}: PoolSettingsProps & {
  close: () => void;
  dashboard: boolean;
}) {
  const { t } = useTranslation();
  const nameFor = useAccountName();
  const { provider, mode, pinned, settings } = pool;
  const choose = (action: () => Promise<unknown>) =>
    void act(async () => {
      await action();
      close();
    });
  const percent = (value?: number | null) => (value == null ? '—' : formatPercentValue(value));

  return (
    <div className={styles.dialog}>
      <p>{t('tpr.router.choose_hint')}</p>
      {provider === 'codex' && <p>{t('tpr.router.websocket_hint')}</p>}
      {mode === 'manual' && (
        <div className={styles.fallback}>
          <Button
            size="sm"
            variant="secondary"
            disabled={busy}
            onClick={() => choose(() => tprApi.routerSetMode(provider, 'auto'))}
          >
            {t('tpr.router.return_auto')}
          </Button>
          <Select
            value={settings.manual_fallback === 'strict' ? 'strict' : 'auto'}
            size="sm"
            ariaLabel={t('tpr.router.fallback_label')}
            disabled={busy}
            onChange={(value) =>
              void act(() => tprApi.routerPatchSettings(provider, { manual_fallback: value }))
            }
            options={[
              { value: 'auto', label: t('tpr.router.fallback_auto') },
              { value: 'strict', label: t('tpr.router.fallback_strict') },
            ]}
          />
        </div>
      )}
      <ul>
        {pool.accounts.map((account, index) => {
          const current = account.id === pool.routing;
          const isPinned = mode === 'manual' && account.id === pinned;
          const name = nameFor(account, index);
          return (
            <li className={styles.choice} key={account.id} aria-label={name}>
              <div className={styles.identity}>
                <strong>{name}</strong>
                {isPinned ? t('tpr.router.pinned') : current ? t('tpr.router.in_use') : null}
                <div className={styles.meta}>
                  <span className={styles.plan}>{account.plan}</span>
                  {t('tpr.router.route_quota', {
                    short: percent(account.short?.remaining),
                    long: percent(account.long?.remaining),
                  })}
                  {account.state !== 'ok' &&
                    t(`tpr.router.state_${account.state}`, { defaultValue: account.state })}
                </div>
              </div>
              <div className={styles.actions}>
                <Button
                  size="sm"
                  variant="secondary"
                  disabled={
                    busy ||
                    (current && mode === 'auto') ||
                    account.role === 'off' ||
                    account.state === 'limited'
                  }
                  onClick={() => choose(() => tprApi.routerSelect(provider, account.id))}
                >
                  {t('tpr.router.use_now')}
                </Button>
                <Button
                  size="sm"
                  variant="ghost"
                  disabled={busy || isPinned}
                  onClick={() => choose(() => tprApi.routerSetMode(provider, 'manual', account.id))}
                >
                  {t('tpr.router.pin')}
                </Button>
              </div>
            </li>
          );
        })}
      </ul>
      {dashboard && (
        <Link
          className={styles.settingsLink}
          to={'/routing?provider=' + encodeURIComponent(provider)}
        >
          <IconSlidersHorizontal size={15} /> {t('tpr.router.routing_settings')}
        </Link>
      )}
    </div>
  );
}

function AccountSettings({
  pool,
  account,
  busy,
  act,
  close,
}: PoolSettingsProps & {
  account: RouterAccount;
  close: () => void;
}) {
  const { t } = useTranslation();
  const limit = pool.settings.account_limits[account.id];
  const [role, setRole] = useState(account.role);
  return (
    <form
      className={styles.dialog}
      onSubmit={(event) => {
        event.preventDefault();
        const data = new FormData(event.currentTarget);
        const short = Number(data.get('short'));
        const long = Number(data.get('long'));
        void act(async () => {
          await tprApi.routerPatchSettings(pool.provider, {
            ...(role !== account.role ? applyRoleChange(pool.settings, account.id, role) : {}),
            account_limits: { [account.id]: { short, long } },
          });
          close();
        }, t('tpr.router.settings_saved'));
      }}
    >
      {account.detail && <PrivateText text={account.detail} />}
      <div className={styles.field}>
        <strong>{t('tpr.router.col_role')}</strong>
        <Select
          value={role}
          fullWidth={false}
          dropdownMinWidth={150}
          ariaLabel={t('tpr.router.col_role')}
          disabled={busy}
          onChange={(value) => setRole(value as AccountRole)}
          options={[
            { value: 'normal', label: t('tpr.router.role_normal') },
            { value: 'reserve', label: t('tpr.router.role_reserve') },
            { value: 'off', label: t('tpr.router.role_off') },
          ]}
        />
      </div>
      <p>{t('tpr.router.accounts_description')}</p>
      <strong className={styles.limits}>{t('tpr.router.limits')}</strong>
      <p>{t('tpr.router.limits_hint')}</p>
      {(['short', 'long'] as const).map((key) => (
        <label key={key} className={styles.field}>
          {t(key === 'short' ? 'tpr.router.keep_short' : 'tpr.router.keep_long')}
          <span>
            <input
              type="number"
              name={key}
              min={0}
              max={100}
              step={1}
              required
              className="input"
              defaultValue={limit?.[key] ?? 0}
              disabled={busy}
            />{' '}
            %
          </span>
        </label>
      ))}
      <p>{t('tpr.router.limits_note')}</p>
      <div className={styles.actions}>
        <Button type="button" variant="ghost" disabled={busy} onClick={close}>
          {t('common.cancel')}
        </Button>
        <Button type="submit" loading={busy}>
          {t('common.save')}
        </Button>
      </div>
    </form>
  );
}

export function AccountWindows({
  pool,
  quota,
  collapsible = false,
  now,
  busy,
  act,
}: Actions & {
  pool?: RouterPool;
  quota?: QuotaPool;
  collapsible?: boolean;
  now: number;
}) {
  const { t, i18n } = useTranslation();
  const nameFor = useAccountName();
  const [choosing, setChoosing] = useState(false);
  const [editingId, setEditingId] = useState<string | null>(null);
  const rows = pool?.accounts.length ? pool.accounts : quotaRows(quota);
  const editing = pool?.accounts.find((account) => account.id === editingId);
  const routed = pool?.enabled
    ? pool.accounts.find((account) => account.id === pool.routing)
    : undefined;
  const color = providerColor(pool?.provider ?? quota?.provider ?? '');
  const fiveHour = t('tpr.router.col_five_hour');
  const weekly = t('tpr.router.col_weekly');

  const windows = (
    <>
      <div className={styles.head} aria-hidden="true">
        <span>{t('tpr.router.col_account')}</span>
        <span>{fiveHour}</span>
        <span>{weekly}</span>
      </div>
      <ul>
        {rows.map((row, index) => {
          const name = nameFor(row, index);
          const account = pool?.accounts[index];
          const limit = pool?.settings.account_limits[row.id];
          const active = row.id === routed?.id;
          return (
            <li key={row.id} className={styles.row} aria-current={active || undefined}>
              <div className={styles.identity}>
                <strong title={name}>{name}</strong>
                <div className={styles.meta}>
                  {row.plan && <span className={styles.plan}>{row.plan}</span>}
                  {active && <span className={styles.active}>{t('tpr.router.in_use')}</span>}
                  {account?.pinned && <span>{t('tpr.router.pinned')}</span>}
                  {account?.role === 'reserve' && <span>{t('tpr.router.role_reserve')}</span>}
                  {row.state !== 'ok' && (
                    <span className={styles.warning}>
                      {t(`tpr.router.state_${row.state}`, { defaultValue: row.state })}
                    </span>
                  )}
                  {account?.stale && (
                    <span className={styles.warning}>{t('tpr.router.stale')}</span>
                  )}
                  {collapsible && !!account?.busySessions && (
                    <span>{t('tpr.router.account_running', { count: account.busySessions })}</span>
                  )}
                  {collapsible && !!account?.idleSessions && (
                    <span>{t('tpr.router.account_idle', { count: account.idleSessions })}</span>
                  )}
                </div>
              </div>
              {(['short', 'long'] as const).map((key) => (
                <WindowMeter
                  key={key}
                  label={name + ' ' + (key === 'short' ? fiveHour : weekly)}
                  remaining={row[key]?.remaining ?? null}
                  resetAt={row[key]?.resetAt ?? null}
                  estimated={row[key]?.estimated}
                  minimum={limit?.[key]}
                  now={now}
                  color={color}
                />
              ))}
              {account && (
                <button
                  type="button"
                  className={styles.more}
                  disabled={busy}
                  aria-haspopup="dialog"
                  aria-label={t('tpr.router.settings_for', { account: name })}
                  title={t('tpr.router.account_settings')}
                  onClick={() => setEditingId(row.id)}
                >
                  <IconEllipsis size={17} />
                </button>
              )}
            </li>
          );
        })}
      </ul>
    </>
  );

  return (
    <section className={styles.windows} aria-label={t('tpr.dashboard.account_windows')}>
      {pool && (
        <div className={styles.route} data-dashboard={!collapsible || undefined}>
          <IconSidebarRouting size={19} style={{ color }} />
          <div className={styles.routeCopy}>
            <div className={styles.destination}>
              {routed ? (
                <>
                  {t('tpr.dashboard.routed')}
                  <strong>{nameFor(routed, rows.indexOf(routed))}</strong>
                </>
              ) : !pool.enabled ? (
                t('tpr.router.disabled')
              ) : (
                t('tpr.dashboard.routed_none')
              )}
            </div>
            {pool.enabled && (
              <p>
                <PrivateText
                  text={
                    pool.routingNote ||
                    t(routed ? 'tpr.router.mode_auto_hint' : 'tpr.router.no_reason')
                  }
                />
              </p>
            )}
            {pool.pause && (
              <p className={styles.warning}>
                {pool.pause.until
                  ? t('tpr.router.paused_until', {
                      when: formatWhen(Date.parse(pool.pause.until), i18n.language),
                    })
                  : t('tpr.router.paused')}
                {pool.waiting > 0 && ' ' + t('tpr.router.waiting_count', { count: pool.waiting })}
              </p>
            )}
            {pool.slowdownSeconds > 0 && (
              <p className={styles.warning}>
                {t('tpr.router.slowdown_on', { seconds: pool.slowdownSeconds })}
              </p>
            )}
          </div>
          <div className={styles.actions}>
            {pool.pause && (
              <Button
                size="sm"
                variant="secondary"
                disabled={busy}
                onClick={() => void act(() => tprApi.routerResume(pool.provider))}
              >
                {t('tpr.router.resume')}
              </Button>
            )}
            {pool.enabled && pool.accounts.length > 0 && (
              <Button
                size="sm"
                variant="secondary"
                disabled={busy}
                aria-haspopup="dialog"
                onClick={() => setChoosing(true)}
              >
                {t('tpr.router.change')}
              </Button>
            )}
          </div>
        </div>
      )}
      {collapsible ? (
        <Collapsible className={styles.roles} label={t('tpr.router.roles_limits')} flush>
          {windows}
        </Collapsible>
      ) : (
        windows
      )}
      {pool && (
        <>
          <Modal
            open={choosing}
            onClose={() => setChoosing(false)}
            closeDisabled={busy}
            width={560}
            title={
              <>
                <ProviderName provider={pool.provider} /> {t('tpr.router.routing')}
              </>
            }
          >
            <RouteChooser
              pool={pool}
              act={act}
              busy={busy}
              close={() => setChoosing(false)}
              dashboard={!collapsible}
            />
          </Modal>
          <Modal
            open={!!editing}
            onClose={() => setEditingId(null)}
            closeDisabled={busy}
            width={460}
            title={
              editing
                ? t('tpr.router.settings_for', { account: nameFor(editing, rows.indexOf(editing)) })
                : null
            }
          >
            {editing && (
              <AccountSettings
                key={editing.id}
                account={editing}
                pool={pool}
                act={act}
                busy={busy}
                close={() => setEditingId(null)}
              />
            )}
          </Modal>
        </>
      )}
    </section>
  );
}
