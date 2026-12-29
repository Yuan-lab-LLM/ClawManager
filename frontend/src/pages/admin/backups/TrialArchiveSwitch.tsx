import { useEffect, useRef, useState } from 'react';
import { Button } from '@fluentui/react-components';
import { useI18n } from '../../../contexts/I18nContext';
import { archiveStep, type SwitchTarget } from './archiveStep';

type Phase = 'waiting' | 'offline' | 'verified' | 'failed' | 'timeout' | 'unchanged' | 'replaced';

// The user database changes during handoff. Do not let an old management
// token trigger the ordinary automatic refresh and redirect while checking it.
export default function TrialArchiveSwitch({ target, onReturn }: { target: SwitchTarget; onReturn: () => void }) {
  const { locale } = useI18n();
  const zh = locale.startsWith('zh');
  const t = (cn: string, en: string) => zh ? cn : en;
  const [phase, setPhase] = useState<Phase>('waiting');
  const [stage, setStage] = useState('');
  const [revision, setRevision] = useState(0);
  const panel = useRef<HTMLElement>(null);

  useEffect(() => {
    panel.current?.focus();
    const controller = new AbortController();
    const deadline = Date.now() + 600_000;
    let timer: number | undefined;
    let polling = false;
    let done = false;
    const token = localStorage.getItem('access_token');
    const signal = () => AbortSignal.any([controller.signal, AbortSignal.timeout(5000)]);
    async function poll() {
      if (polling || done || controller.signal.aborted) return;
      polling = true;
      window.clearTimeout(timer);
      let next: Phase = 'offline';
      try {
        const response = await fetch('/api/v1/trial-runtime/archive-ready', {
          headers: { 'X-Trial-Resume-Run': target.run, 'X-Trial-Resume-Job': target.job },
          signal: signal(), credentials: 'omit', cache: 'no-store', redirect: 'error',
        });
        if (response.status === 204 && response.headers.get('X-Trial-Resume-Job') === target.job) {
          next = 'verified';
        } else {
          const res = await fetch('/api/v1/admin/system-backup/trial/archives/' + target.run + '/resume', {
            headers: token ? { Authorization: 'Bearer ' + token } : {}, signal: signal(), cache: 'no-store', redirect: 'error',
          });
          if (res.ok) {
            const status = await res.json();
            if (status.restore_run_id !== target.run || status.apply_uid !== target.job) next = 'replaced';
            else {
              if (!controller.signal.aborted) setStage(status.stage ?? '');
              if (status.state === 'failed') next = 'failed';
              else if (status.state === 'ready' || status.state === 'blocked') next = 'unchanged';
              else if (status.state === 'switching' || status.state === 'complete') next = 'waiting';
            }
          }
        }
      } catch {
        // The old Pod stops before the restored site can answer.
      }
      polling = false;
      if (controller.signal.aborted) return;
      if (next === 'verified' && token && localStorage.getItem('access_token') === token) {
        localStorage.removeItem('access_token');
        localStorage.removeItem('refresh_token');
      }
      if (next === 'waiting' || next === 'offline') {
        if (Date.now() >= deadline) next = 'timeout';
        else timer = window.setTimeout(poll, 3000);
      }
      done = next !== 'waiting' && next !== 'offline';
      setPhase(next);
    }
    void poll();
    window.addEventListener('online', poll);
    return () => {
      controller.abort();
      window.clearTimeout(timer);
      window.removeEventListener('online', poll);
    };
  }, [target, revision]);

  const message = {
    waiting: t('正在恢复归档环境，请保持此页打开。', 'Restoring the archived environment. Keep this tab open.'),
    offline: t('暂时无法连接，正在自动核对恢复结果。请勿重复提交。', 'Reconnecting to verify the switch. Do not submit again.'),
    verified: t('已确认归档环境启动，请用该环境的账号登录。', 'The archived site is ready. Sign in with an account from that site.'),
    failed: t('恢复任务失败，请联系管理员检查当前环境。', 'The switch failed. Ask an administrator to inspect the site.'),
    timeout: t('暂时无法确认恢复结果，请重新检查或联系管理员。', 'The switch could not be verified. Check again or contact an administrator.'),
    replaced: t('归档任务已更换，请返回查看当前状态。', 'The registered job has changed. Return to review the latest status.'),
    unchanged: t('尚未检测到本次切换，请返回核对任务状态。', 'No switch detected. Return to check the current task.'),
  }[phase];
  const step = archiveStep(stage, zh);
  return <section className="app-panel min-w-0 space-y-3 p-4 text-sm" tabIndex={-1} ref={panel}>
    <h2 className="break-all text-base font-semibold">{t('归档环境', 'Archived environment')} · {target.name}</h2>
    <p role="status">{message}</p>
    {step && (phase === 'waiting' || phase === 'failed') && <p>{t('最近一步', 'Last step')} · {step}</p>}
    {phase === 'verified' && <a className="underline" href="/login?restored=1">{t('重新登录', 'Sign in again')}</a>}
    {phase === 'timeout' && <Button onClick={() => { setPhase('waiting'); setRevision(n => n + 1); }}>{t('重新检查', 'Check again')}</Button>}
    {['failed', 'unchanged', 'replaced'].includes(phase) && <Button onClick={onReturn}>{t('返回恢复管理', 'Back to restore management')}</Button>}
  </section>;
}
