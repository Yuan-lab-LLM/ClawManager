import { Badge, MessageBar, MessageBarBody } from '@fluentui/react-components';
import { size } from './trialBytes';
import { checkName, checkStatus, type RestoreCheck } from './trialCheckLabels';

export type WorkspaceCapacity = { reference_bytes: number; lite_archive: boolean; available_bytes?: number };

export function WorkspaceSpace({ capacity, warning, zh }: { capacity?: WorkspaceCapacity; warning: boolean; zh: boolean }) {
  if (!capacity) return null;
  const { reference_bytes: reference, available_bytes: available, lite_archive: lite } = capacity;
  return <div className="space-y-1">
    <p className="flex flex-wrap gap-x-4 gap-y-1 tabular-nums">
      <strong>{zh ? '共享工作区卷' : 'Shared workspace volume'}</strong>
      <span>{zh ? '备份参考大小' : 'Backup reference size'} {size(reference)}</span>
      <span>{available === undefined ? (zh ? '可用空间未知' : 'Free space unknown') : (zh ? '可用 ' : 'Free ') + size(available)}</span>
    </p>
    <p className="text-[var(--cm-muted)]">
      {lite && (zh ? 'Lite 工作区按归档大小估算。' : 'Lite workspaces use archive size. ')}
      {zh ? '仅估算共享工作区文件，不含数据库、独立卷和文件系统开销。' : 'Only shared workspace files are counted. Database, dedicated volumes and filesystem overhead are excluded.'}
    </p>
    {warning && <MessageBar intent="warning" layout="multiline"><MessageBarBody>
      {available !== undefined ? (zh ? '可用空间可能不足，请在恢复前检查工作区卷或扩容。' : 'Space may be insufficient. Check or expand the workspace volume before restoring.')
        : (zh ? '无法读取可用空间，请在恢复前检查工作区卷。' : 'Could not read free space. Check the workspace volume before restoring.')}
    </MessageBarBody></MessageBar>}
  </div>;
}

export function RestoreChecks({ checks, zh }: { checks?: RestoreCheck[]; zh: boolean }) {
  if (!checks?.length) return null;
  return <div className="flex flex-wrap items-center gap-x-5 gap-y-2">
    <strong>{zh ? '数据一致性检查' : 'Data consistency checks'}</strong>
    <dl className="flex flex-wrap gap-x-5 gap-y-2">
      {checks.map(({ kind, passed }) => <div key={kind} className="flex items-center gap-2">
        <dt>{checkName(kind, zh)}</dt>
        <dd><Badge appearance="outline" color={passed ? 'success' : 'danger'}>{checkStatus(passed, zh)}</Badge></dd>
      </div>)}
    </dl>
  </div>;
}
