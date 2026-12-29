import { checkName, checkStatus } from './trialCheckLabels';
import type { Entry } from './TrialHistory';
import { groups } from './trialDetailGroups';
import { downloadTrialBlob } from './trialRestoreHandoff';
import { restoreIssueText } from './trialRestoreIssue';

export function downloadRestoreRecord(entry: Entry, zh: boolean, label: (code: string) => string) {
  if (entry.kind !== 'restore' || !['succeeded', 'failed'].includes(entry.status)) return;
  const t = (cn: string, en: string) => zh ? cn : en;
  const locale = t('zh-CN', 'en');
  const date = (ms: number) => new Date(ms).toLocaleString(locale, { timeZone: 'Asia/Shanghai', hourCycle: 'h23' });
  const success = entry.status === 'succeeded';
  const lines = [
    success ? t('恢复成功', 'Restore succeeded') : t('恢复失败', 'Restore failed'),
    '',
    t('开始时间', 'Started') + ' (UTC+8)    ' + date(entry.started_ms),
  ];
  if (entry.finished_ms) {
    lines.push(t('结束时间', 'Finished') + ' (UTC+8)    ' + date(entry.finished_ms));
    if (entry.finished_ms >= entry.started_ms) {
      lines.push(t('耗时', 'Duration') + '    ' + ((entry.finished_ms - entry.started_ms) / 1000).toFixed(1) + t(' 秒', ' s'));
    }
  }
  if (!success) {
    lines.push('', t('失败阶段', 'Failed stage') + '    ' + label(entry.stage),
      restoreIssueText({ code: entry.error || 'failed', stage: entry.stage, zh, label }));
  }
  if (entry.restore_checks?.length) {
    lines.push('', t('数据一致性检查', 'Data consistency checks'));
    for (const { kind, passed } of entry.restore_checks) {
      lines.push('  ' + checkName(kind, zh) + '    ' + checkStatus(passed, zh));
    }
  }
  const progress = entry.progress;
  if (progress && progress.total > 0) {
    const name = entry.stage === 'verify_workspace_files' ? t('已复核工作区', 'Workspaces verified')
      : entry.stage === 'restore_workspace_files' ? t('已写入工作区', 'Workspaces written')
      : t('已处理工作区', 'Workspaces processed');
    lines.push('', name + '    ' + progress.completed + ' / ' + progress.total);
    if (progress.instance_id) lines.push(t('相关实例', 'Affected instance') + '    #' + progress.instance_id);
  }
  const counts = entry.counts;
  if (success && counts) {
    const language = zh ? 0 : 1;
    for (const group of groups) {
      const items = group.items.filter(([key]) => counts[key] > 0);
      if (!items.length) continue;
      lines.push('', group.title[language]);
      for (const [key, names] of items) lines.push('  ' + names[language] + '    ' + counts[key].toLocaleString(locale));
    }
  }
  lines.push('', t('记录信息', 'Record details'));
  if (entry.backup_id) lines.push(t('备份 ID', 'Backup ID') + '    ' + entry.backup_id);
  lines.push(t('任务 ID', 'Task ID') + '    ' + entry.id);
  if (entry.actor_id) lines.push(t('操作人', 'Operator') + '    #' + entry.actor_id);
  downloadTrialBlob('restore-' + entry.id + '.txt', new Blob(['\uFEFF', lines.join('\r\n') + '\r\n'], { type: 'text/plain;charset=utf-8' }));
}
