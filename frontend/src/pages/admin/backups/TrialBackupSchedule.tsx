import { useEffect, useRef, useState } from 'react';
import { Button, Dropdown, Field, Input, Option } from '@fluentui/react-components';
import { isAxiosError } from 'axios';
import { useI18n } from '../../../contexts/I18nContext';
import api from '../../../services/api';

type Plan = {
  revision: string;
  enabled: boolean;
  time: string;
  weekday: number;
  next_ms: number;
  last_ms?: number;
  last_status?: string;
  stale?: boolean;
  workspace_unavailable?: boolean;
  last_static_snapshot?: boolean;
  verified_count?: number;
  changed_count?: number;
  unavailable_count?: number;
  issues?: { id: string; started_ms: number; state: string }[];
};

export default function TrialBackupSchedule({ ready, verification = false, revision, onChecked }: {
  ready: boolean; verification?: boolean; revision?: string; onChecked?: (value: string) => void;
}) {
  const endpoint = '/admin/system-backup/trial/' + (verification ? 'verification' : 'schedule');
  const { locale } = useI18n();
  const zh = locale.startsWith('zh');
  const [plan, setPlan] = useState<Plan>();
  const [draft, setDraft] = useState<Plan>();
  const [saving, setSaving] = useState(false);
  const [problem, setProblem] = useState<'read' | 'write' | 'conflict'>();
  const [runError, setRunError] = useState(false);
  const running = verification && plan?.last_status === 'running';
  const [reload, setReload] = useState(0);
  const toggle = useRef<HTMLButtonElement>(null);
  const frequency = useRef<HTMLButtonElement>(null);
  const editing = !!draft;
  const returnFocus = useRef(false);

  useEffect(() => {
    if (!editing && !saving && returnFocus.current) {
      returnFocus.current = false;
      toggle.current?.focus();
    }
  }, [editing, saving]);
  const periods = zh
    ? ['每天', '每周日', '每周一', '每周二', '每周三', '每周四', '每周五', '每周六']
    : ['Daily', 'Every Sunday', 'Every Monday', 'Every Tuesday', 'Every Wednesday', 'Every Thursday', 'Every Friday', 'Every Saturday'];
  const outcomes: Record<string, string> = zh ? {
    succeeded: '备份成功', failed: '备份失败', running: '备份中', missed: '错过执行时间，已跳过',
    trial_task_running: '其他任务进行中，已跳过', history_unavailable: '无法写入任务记录',
    admin_unavailable: '原管理员权限已失效，计划已暂停', unknown: '结果待确认',
  } : {
    succeeded: 'Succeeded', failed: 'Failed', running: 'Running', missed: 'Skipped after missed start',
    trial_task_running: 'Skipped while busy', history_unavailable: 'Could not write task history',
    admin_unavailable: 'Paused because the owner lost admin access', unknown: 'Status unknown',
  };
  const checks: Record<string, string> = zh ? {
    succeeded: '全部通过', running: '正在校验', missed: '错过执行时间，已跳过', empty: '没有可校验的备份',
    issues: '发现异常', busy: '其他任务占用，校验未完成', interrupted: '校验中断，请重新校验',
    failed: '校验未完成，请重试', admin_unavailable: '原管理员权限已失效，计划已暂停',
  } : {
    succeeded: 'All passed', running: 'Checking', missed: 'Skipped after missed start', empty: 'No backups to check',
    issues: 'Issues found', busy: 'Check interrupted by another task', interrupted: 'Interrupted. Run again.',
    failed: 'Incomplete. Try again.', admin_unavailable: 'Paused because the owner lost admin access',
  };
  const stamp = (ms: number) => new Date(ms).toLocaleString(locale, {
    month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', hourCycle: 'h23', timeZone: 'Asia/Shanghai',
  });

  useEffect(() => {
    if (editing) {
      frequency.current?.focus();
      return;
    }
    const controller = new AbortController();
    let pending = false;
    async function load() {
      if (pending || controller.signal.aborted) return;
      pending = true;
      try {
        const { data } = await api.get<Plan>(endpoint, { signal: controller.signal });
        if (!controller.signal.aborted) {
          setPlan(data);
          setProblem(undefined);
          if (verification && data.last_ms) onChecked?.([data.last_ms, data.last_status, data.verified_count, data.changed_count, data.unavailable_count].join('/'));
        }
      } catch {
        if (!controller.signal.aborted) setProblem('read');
      } finally { pending = false; }
    }
    void load();
    const timer = window.setInterval(load, running ? 2500 : 30_000);
    window.addEventListener('focus', load);
    window.addEventListener('online', load);
    return () => {
      controller.abort();
      window.clearInterval(timer);
      window.removeEventListener('focus', load);
      window.removeEventListener('online', load);
    };
  }, [editing, reload, revision, endpoint, running, verification, onChecked]);

  function close() {
    setDraft(undefined);
    setProblem(undefined);
    returnFocus.current = true;
  }

  async function save(enable: boolean) {
    if (!draft || !plan || saving) return;
    setSaving(true);
    setProblem(undefined);
    try {
      const { revision, time, weekday } = enable ? draft : plan;
      const { data } = await api.put<Plan>(endpoint, { revision, time, weekday, enabled: enable });
      setPlan(data);
      close();
    } catch (error) {
      if (!verification && isAxiosError(error) && error.response?.data?.code === 'schedule_workspace_unavailable') {
        setPlan({ ...plan, workspace_unavailable: true });
      } else {
        setProblem(isAxiosError(error) && error.response?.status === 409 ? 'conflict' : 'write');
      }
    } finally { setSaving(false); }
  }

  async function runChecks() {
    if (!plan || running || saving || !ready) return;
    setSaving(true);
    setRunError(false);
    try {
      await api.post(endpoint + '/run', { revision: plan.revision, last_ms: plan.last_ms ?? 0 });
      setPlan({ ...plan, last_status: 'running', verified_count: 0, changed_count: 0, unavailable_count: 0 });
    } catch {
      setRunError(true);
    } finally {
      setSaving(false);
      setReload(n => n + 1);
    }
  }

  const title = verification ? (zh ? '自动校验' : 'Schedule checks') : (zh ? '定时备份' : 'Schedule backups');
  const touch = 'max-md:!min-h-11';
  const blocked = !verification && !!plan?.workspace_unavailable;
  const valid = !!draft && /^([01]\d|2[0-3]):[0-5]\d$/.test(draft.time);
  return <div className="min-w-0 text-sm">
    <div className="flex flex-wrap items-center gap-2">
      <Button ref={toggle} className={touch} aria-expanded={editing} disabled={!plan || saving || problem === 'read'}
        onClick={() => editing ? close() : setDraft(plan)}>{title}</Button>
      {verification && !editing && <Button className={touch} disabledFocusable={!plan || saving || running || !ready || problem === 'read'}
        onClick={() => void runChecks()}>{running ? (zh ? '正在校验…' : 'Checking…') : (zh ? '立即校验全部' : 'Check all now')}</Button>}
      {problem === 'read' ? <>
        <span role="alert">{verification ? (zh ? '无法读取校验计划' : 'Could not load check schedule') : (zh ? '无法读取备份计划' : 'Could not load schedule')}</span>
        <Button className={touch} onClick={() => setReload(n => n + 1)}>{zh ? '重试' : 'Retry'}</Button>
      </> : !plan ? <span role="status">{zh ? '正在读取计划…' : 'Loading schedule…'}</span>
        : <span role="status" className="text-[var(--cm-muted)]">
          {plan.stale && plan.enabled ? (zh ? '环境登记已变更，请重新确认计划' : 'Environment changed. Review your schedule.')
            : plan.enabled ? <>{periods[plan.weekday + 1]} {plan.time} · {zh ? '下次' : 'Next'} {stamp(plan.next_ms)} (UTC+8)</>
              : plan.revision && !verification ? (zh ? '已暂停' : 'Paused') : (zh ? '未启用' : 'Off')}
          {!!plan.last_ms && <> · {running ? (zh ? '开始于' : 'Started') : (zh ? '上次' : 'Last')} {stamp(plan.last_ms)} (UTC+8) · {(verification ? checks : outcomes)[plan.last_status ?? ''] ?? outcomes.unknown}</>}
          {!verification && plan.last_static_snapshot && (zh ? '（使用预制快照）' : ' (used a registered snapshot)')}
          {verification && !!plan.last_ms && ['running', 'issues', 'succeeded', 'failed', 'busy', 'interrupted'].includes(plan.last_status ?? '') &&
            <> · {zh ? `通过 ${plan.verified_count} 份，校验不符 ${plan.changed_count} 份，无法读取 ${plan.unavailable_count} 份`
              : `${plan.verified_count} passed, ${plan.changed_count} mismatched, ${plan.unavailable_count} unreadable`}</>}
        </span>}
    </div>
    {blocked && (plan?.enabled || editing) && <p role="alert" className="mt-2 max-w-2xl text-[var(--cm-warning)]">
      {zh ? '无法读取实时工作区，定时备份无法执行。请联系管理员核对工作区来源和只读挂载。'
        : 'Scheduled backups cannot run. Ask an administrator to check the live workspace and its read-only mount.'}
    </p>}
    {verification && runError && <p role="alert" className="mt-2 text-[var(--cm-error)]">{zh
      ? '未能确认校验已开始，请检查任务和校验状态后重试。' : 'Start unconfirmed. Check current tasks before retrying.'}</p>}
    {verification && !!plan?.issues?.length && <div role="alert" className="mt-2 space-y-1 break-words text-[var(--cm-error)]">
      <strong>{zh ? '以下备份需要检查，请在备份与恢复记录中复检。' : 'Review these backups in backup and restore history.'}</strong>
      {plan.issues.slice(0, 5).map(item => <p key={item.id} className="break-all">
        {stamp(item.started_ms)} (UTC+8) · {item.state === 'changed' ? (zh ? '归档校验不符' : 'Archive mismatch') : (zh ? '文件无法读取' : 'Files unreadable')} · {item.id}
      </p>)}
      {plan.issues.length > 5 && <p>{zh ? '仅显示最近 5 份异常备份。' : 'Showing the five most recent affected backups.'}</p>}
    </div>}
    {draft && <form className="app-panel mt-3 space-y-3 p-4" aria-label={title}
      onKeyDown={event => {
        if (!saving && event.key === 'Escape' && !event.defaultPrevented && frequency.current?.getAttribute('aria-expanded') !== 'true') close();
      }}
      onSubmit={event => { event.preventDefault(); if (valid && ready && !blocked && problem !== 'conflict') void save(true); }}>
      <div className="flex flex-wrap gap-3">
        <Field label={zh ? '执行频率' : 'Frequency'} className="min-w-0 max-md:w-full">
          <Dropdown ref={frequency} className="!min-w-0 max-md:!min-h-11 md:w-52" disabled={saving}
            value={periods[draft.weekday + 1]} selectedOptions={[String(draft.weekday)]}
            onOptionSelect={(_, item) => { if (item.optionValue) setDraft({ ...draft, weekday: Number(item.optionValue) }); }}>
            {periods.map((label, i) => <Option key={label} value={String(i - 1)}>{label}</Option>)}
          </Dropdown>
        </Field>
        <Field label={zh ? '执行时间（北京时间）' : 'Start time (UTC+8)'} className="min-w-0 max-md:w-full"
          validationMessage={!valid ? (zh ? '请输入 00:00 至 23:59 的时间' : 'Enter a time from 00:00 to 23:59') : undefined}>
          <Input className={touch} type="time" disabled={saving} value={draft.time}
            onChange={(_, data) => setDraft({ ...draft, time: data.value })} />
        </Field>
      </div>
      {verification ? <p>{zh ? '逐份读取当前源端记录中的备份文件并核对摘要，包含已锁定的备份。暂停计划不影响已开始的校验。'
        : 'Reads and checks each recorded source backup, including locked backups. Pausing does not stop an active check.'}</p> : <>
      <p>{zh ? '每次从当前工作区采集并复核 Lite 实例和团队文件，不含 Pro 实例。'
        : 'Each run captures and checks current Lite instance and team files. Excludes Pro instances.'}</p>
      <p className="text-[var(--cm-muted)]">{zh ? '执行时需保持实例和团队停止。已有任务时跳过本次，自动清理按保留策略执行。'
        : 'Instances and teams must be stopped. Busy runs are skipped. Retention settings apply.'}</p>
      </>}
      {problem === 'conflict' && <p role="alert">{zh ? '计划已被其他人修改，请关闭后重新打开。' : 'Schedule changed. Close and reopen to review.'}</p>}
      {problem === 'write' && <p role="alert">{zh ? '未能确认保存结果，请关闭后重新检查。' : 'Save unconfirmed. Close and check the schedule again.'}</p>}
      <div className="flex flex-wrap gap-2">
        <Button className={touch} appearance="primary" type="submit" disabled={blocked || !valid || !ready || saving || problem === 'conflict'}>
          {plan?.enabled ? (zh ? '保存计划' : 'Save schedule') : (zh ? '启用计划' : 'Enable schedule')}
        </Button>
        {plan?.enabled && <Button className={touch} type="button" disabled={saving || problem === 'conflict'}
          onClick={() => void save(false)}>{zh ? '暂停计划' : 'Pause schedule'}</Button>}
        <Button className={touch} type="button" disabled={saving} onClick={close}>{zh ? '取消' : 'Cancel'}</Button>
      </div>
    </form>}
  </div>;
}
