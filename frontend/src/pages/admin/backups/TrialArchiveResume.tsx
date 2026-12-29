import { useEffect, useRef, useState } from 'react';
import { Button } from '@fluentui/react-components';
import { archiveStep, type SwitchTarget } from './archiveStep';
import ConfirmDialog from '../../../components/ConfirmDialog';
import { useI18n } from '../../../contexts/I18nContext';
import api from '../../../services/api';

type Status = {
  stage?: string;
  state: 'pending' | 'checking' | 'ready' | 'check_failed' | 'blocked' | 'switching' | 'failed' | 'complete';
  restore_run_id: string;
  check_uid: string;
  apply_uid: string;
};

type Props = { onSwitch: (target: SwitchTarget) => void; run: string; name: string; disabled: boolean; available: boolean };

export default function TrialArchiveResume({ run, name, disabled, available, onSwitch }: Props) {
  const { locale } = useI18n();
  const t = (cn: string, en: string) => locale.startsWith('zh') ? cn : en;
  const [status, setStatus] = useState<Status>();
  const [confirm, setConfirm] = useState<Status>();
  const [sending, setSending] = useState(false);
  const [error, setError] = useState(false);
  const [retry, setRetry] = useState(0);
  const busy = useRef(false);
  const path = '/admin/system-backup/trial/archives/' + run;
  const state = status?.state;
  const step = archiveStep(status?.stage, locale.startsWith('zh'));

  useEffect(() => {
    if (sending) return;
    const controller = new AbortController();
    let timer: number | undefined;
    let active = false;
    let failures = 0;
    async function load() {
      if (active) return;
      active = true;
      window.clearTimeout(timer);
      try {
        const { data } = await api.get<Status>(path + '/resume', { timeout: 15000, signal: controller.signal });
        if (controller.signal.aborted) return;
        if (data.restore_run_id !== run || !data.check_uid || !data.apply_uid) throw Error();
        if (data.state === 'switching' || data.state === 'complete') {
          onSwitch({ run, name, job: data.apply_uid });
          return;
        }
        failures = 0;
        setConfirm(undefined);
        setStatus(data);
        setError(false);
        if (data.state === 'checking') timer = window.setTimeout(load, 3000);
      } catch {
        if (!controller.signal.aborted) {
          setConfirm(undefined);
          setError(true);
          if (++failures <= 5) timer = window.setTimeout(load, 3000);
        }
      } finally {
        active = false;
      }
    }
    void load();
    window.addEventListener('online', load);
    return () => {
      window.removeEventListener('online', load);
      controller.abort();
      window.clearTimeout(timer);
    };
  }, [path, run, retry, sending, name, onSwitch]);

  async function submit(snapshot: Status) {
    const apply = snapshot.state === 'ready';
    if (busy.current || disabled || !available || error || snapshot !== status || (apply && snapshot !== confirm)) return;
    busy.current = true;
    setSending(true);
    try {
      const { data } = await api.post<Status>(path + (apply ? '/resume' : '/check'), {
        check_uid: snapshot.check_uid, apply_uid: snapshot.apply_uid, confirm: apply,
      }, { timeout: 18000 });
      if (data.restore_run_id !== run || data.apply_uid !== snapshot.apply_uid || data.check_uid !== snapshot.check_uid) throw Error();
      if (apply) onSwitch({ run, name, job: snapshot.apply_uid });
      else setStatus(data);
    } catch {
      if (apply) onSwitch({ run, name, job: snapshot.apply_uid });
      else setError(true);
    } finally {
      setConfirm(undefined);
      busy.current = false;
      setSending(false);
    }
  }

  const messages = {
    pending: t('归档环境还包含上次恢复后、归档前保存的更改。', 'The archived environment also includes changes saved after the last restore.'),
    checking: t('正在检查原包、数据库、存储卷和团队凭据…', 'Checking the package, databases, volumes and team credentials…'),
    ready: t('归档环境预检通过', 'Environment check passed'),
    blocked: t('原备份不可用，请检查导入记录。', 'Original backup unavailable. Check imported copies.'),
    check_failed: t('归档环境预检失败，未切换环境。请联系管理员检查归档任务。', 'Check failed. No switch was made. Ask an administrator to review the job.'),
    switching: t('正在接管，管理页会短暂断开。请稍后用归档环境的账号重新登录。', 'Switching sites. This session may disconnect. Sign in again with the archived account.'),
    failed: t('接管未完成，请联系管理员检查环境状态。', 'Switch incomplete. Ask an administrator to check the site.'),
    complete: t('接管任务已完成，请重新登录。', 'The switch has finished. Sign in again.'),
  };
  const message = error ? t('暂时无法确认任务状态，请重新检查。', 'Task status unavailable. Check again.')
    : !available ? messages.blocked : step && state === 'checking' ? t('预检中', 'Checking') + ' · ' + step
      : step && state === 'check_failed' ? t('预检失败，未切换环境。最近一步', 'Check failed. No switch was made. Last step') + ' · ' + step
        : state ? messages[state] : t('正在读取接管状态…', 'Loading status…');
  const touch = 'max-md:!min-h-11';
  return <div className="flex w-full flex-wrap items-center gap-2">
    <span role="status">{message}</span>
    {error && <Button className={touch} disabled={sending} onClick={() => setRetry(n => n + 1)}>{t('重新检查', 'Check again')}</Button>}
    {!error && available && status && (state === 'pending' || state === 'ready') &&
      <Button className={touch} appearance={state === 'ready' ? 'primary' : 'secondary'} disabled={disabled || sending}
        onClick={() => state === 'ready' ? setConfirm(status) : void submit(status)}>
        {state === 'ready' ? t('恢复归档时的环境', 'Resume archived environment') : t('恢复归档时的环境（先预检）', 'Resume archived environment (check first)')}
      </Button>}
    <ConfirmDialog open={!!confirm} loading={sending} destructive
      title={t('恢复归档环境 ' + name + '？', 'Resume archived environment ' + name + '?')}
      message={t('将使用归档时的数据库、工作区和技能库，保留上次恢复后、归档前保存的更改。管理入口会暂停，请用归档环境的账号重新登录。',
        'The management session will disconnect. The site will use the archived database, workspaces and skills, including changes saved after the original restore. Sign in with the archived account.')}
      confirmLabel={t('确认恢复归档环境', 'Confirm resume')} cancelLabel={t('取消', 'Cancel')}
      onCancel={() => setConfirm(undefined)} onConfirm={() => { if (confirm) void submit(confirm); }} />
  </div>;
}
