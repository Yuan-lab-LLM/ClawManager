import { Badge, MessageBar, MessageBarBody, MessageBarTitle, ProgressBar } from '@fluentui/react-components';

import { WorkspaceSpace, type WorkspaceCapacity } from './TrialRestoreChecks';
import { restoreIssueText } from './trialRestoreIssue';

type LocaleProps = { zh: boolean; label: (code: string) => string };

export function RestoreIssue(props: Parameters<typeof restoreIssueText>[0]) {
  return <span>{restoreIssueText(props)}</span>;
}

export function PreflightSummary({ capacity, problem, readback, digestOK, pinned, zh, label }: LocaleProps & {
  capacity?: WorkspaceCapacity; problem?: string; readback: boolean; digestOK: boolean; pinned: boolean;
}) {
  const reviewSpace = !!capacity && (capacity.available_bytes === undefined || capacity.available_bytes <= capacity.reference_bytes);
  const pending = zh ? '未确认' : 'Unconfirmed';
  const passed = zh ? '通过' : 'Passed';
  const rows: [string, string, 'informative' | 'success' | 'warning'][] = [
    [zh ? '备份读回' : 'Backup readback', readback ? passed : pending, readback ? 'success' : 'informative'],
    [pinned ? (zh ? '交接单摘要' : 'Handoff digest') : (zh ? '密文摘要' : 'Ciphertext digest'),
      problem === 'handoff_mismatch' ? (zh ? '不匹配' : 'Mismatch') : !digestOK ? pending
        : pinned ? (zh ? '匹配' : 'Matched') : (zh ? '已读取' : 'Received'), problem === 'handoff_mismatch' ? 'warning' : digestOK ? 'success' : 'informative'],
    [zh ? '恢复条件' : 'Restore requirements', problem ? (zh ? '未通过' : 'Blocked') : reviewSpace ? pending : passed,
      problem || reviewSpace ? 'warning' : 'success'],
  ];
  return <div className="space-y-2">
    {problem ? <MessageBar intent="warning" layout="multiline"><MessageBarBody>
      <MessageBarTitle>{zh ? '暂不可恢复' : 'Restore blocked'}</MessageBarTitle>
      <RestoreIssue code={problem} zh={zh} label={label} />
    </MessageBarBody></MessageBar> : reviewSpace ? <p className="font-semibold">
      {zh ? '备份读回通过，工作区空间待确认' : 'Backup readback passed. Check available workspace storage before restoring.'}
    </p> : <p className="font-semibold text-[var(--cm-success)]">
      {zh ? '产物读回和恢复内容预检通过' : 'Artifact readback and restore content checks passed'}
    </p>}
    <dl className="flex flex-wrap gap-x-6 gap-y-2">
      {rows.map(([title, state, color]) => <div key={title} className="flex items-center gap-2">
        <dt>{title}</dt><dd><Badge appearance="outline" color={color}>{state}</Badge></dd>
      </div>)}
    </dl>
    <WorkspaceSpace capacity={capacity} warning={reviewSpace && !problem} zh={zh} />
  </div>;
}

export function RestoreProgress({ stage, progress, zh, label }: LocaleProps & {
  stage: string; progress?: { completed: number; total: number };
}) {
  const quantified = (stage === 'restore_workspace_files' || stage === 'verify_workspace_files') &&
    progress && progress.total > 0 && progress.completed >= 0 && progress.completed <= progress.total;
  const title = label(stage);
  return <div className="space-y-2">
    <div className="flex flex-wrap justify-between gap-x-4">
      <span>{zh ? '当前阶段 · ' : 'Current stage · '}{title}</span>
      {quantified && <span className="tabular-nums">{Math.floor(100 * progress.completed / progress.total)}%</span>}
    </div>
    <ProgressBar aria-label={title} value={quantified ? progress.completed / progress.total : undefined} />
  </div>;
}
