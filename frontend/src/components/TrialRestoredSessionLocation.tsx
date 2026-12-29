import { useState } from 'react';
import { Button } from '@fluentui/react-components';
import type { TrialRestoredSession } from '../services/trialRuntimeResult';

export default function TrialRestoredSessionLocation({ session, zh, onSelectProject, selecting }: {
  session: TrialRestoredSession;
  zh: boolean;
  onSelectProject?: () => void;
  selecting?: boolean;
}) {
  const [copyStatus, setCopyStatus] = useState('');
  const project = session.project_path;

  async function copyProject(path: string) {
    try {
      await navigator.clipboard.writeText(path);
      setCopyStatus(zh ? '已复制项目路径' : 'Project path copied');
    } catch {
      setCopyStatus(zh ? '复制失败，请选择并复制路径。' : 'Could not copy the path. Select and copy it manually.');
    }
  }

  return <aside aria-label={zh ? '恢复会话位置' : 'Restored session location'} className="min-w-0 rounded-md border border-[var(--cm-border-subtle)] bg-[var(--cm-subtle)] px-3 py-2 text-sm text-[var(--cm-text)]">
    <p className="break-words"><span className="font-semibold">{zh ? '恢复会话' : 'Restored session'}</span> · {session.title || session.id}
      {session.agent && <span className="text-[var(--cm-muted)]"> · Agent {session.agent}</span>}
    </p>
    {project && <div className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1">
      <code className="min-w-0 break-all">{project}</code>
      <Button appearance="subtle" size="small" onClick={() => void copyProject(project)} className="max-md:!min-h-11">
        {zh ? '复制项目路径' : 'Copy project path'}
      </Button>
      {onSelectProject && <Button appearance="secondary" size="small" disabled={selecting}
        onClick={onSelectProject} className="max-md:!min-h-11">
        {zh ? '设为默认项目并重启' : 'Set default project and restart'}
      </Button>}
      <span aria-live="polite">{copyStatus}</span>
    </div>}
  </aside>;
}
