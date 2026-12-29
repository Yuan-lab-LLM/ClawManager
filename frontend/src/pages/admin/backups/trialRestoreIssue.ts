type Text = [string, string];
type LocaleProps = { zh: boolean; label: (code: string) => string };

const messages: Record<string, Text> = {
  trial_task_running: ['已有任务正在执行。等待任务结束后重新预检。', 'Another operation is running. Run preflight again after it finishes.'],
  preflight_unavailable: ['未能获取预检结果。请检查环境就绪状态，再点击“检查此备份”。', 'Preflight did not return a result. Check environment readiness, then check this backup again.'],
  preflight_incomplete: ['无法确认备份读回结果或密文摘要。请核对导入副本后重新预检。', 'Could not confirm readback or the ciphertext digest. Check the imported copy and run preflight again.'],
  preflight_mismatch: ['预检返回了另一份备份的编号。请重新选择副本。', 'Preflight returned a different backup ID. Select the copy again.'],
  handoff_mismatch: ['目标导入的密文摘要与交接单不一致。请核对交付包后重新导入。', 'The imported ciphertext digest differs from the handoff. Check the package before importing again.'],
  restore_unconfirmed: ['无法确认恢复请求是否已受理。请先查看恢复任务和记录，避免重复提交。', 'The restore request could not be confirmed. Check the current task and history before submitting again.'],
  restore_forbidden: ['没有执行此操作的权限。请核对当前管理员账号。', 'Permission denied. Check the current administrator account.'],
  capacity: ['恢复内容超过目标限制。请核对备份规模、目标容量和配额。', 'Restore limits exceeded. Check backup size, target capacity and quotas.'],
  schema: ['表结构不兼容。请检查目标库是否已完成迁移。', 'Incompatible schema. Check the target database migrations.'],
  isolation: ['目标隔离检查未通过。请核对源库与目标库身份以及读写账号。', 'Isolation check failed. Verify source and target database identities and accounts.'],
  database: ['目标数据库操作失败。请检查连接和读写权限。', 'Database operation failed. Check target connectivity and permissions.'],
  placement: ['无法匹配目标资源。请核对命名空间、存储类和工作区卷。', 'Target placement failed. Check the namespace, storage class and workspace volumes.'],
  history_unavailable: ['无法保存任务记录。请先检查管理库连接和写入权限。', 'Could not save the task. Check management database connectivity and write permissions.'],
  restore_artifact_missing: ['缺少备份文件或回执。请核对备份 ID，并确认交付包已导入。', 'Backup files or receipt missing. Check the backup ID and confirm the package was imported.'],
  restore_artifact_readback: ['无法校验或解密备份。请先校验导入副本，再核对备份密钥。', 'Integrity or decryption check failed. Verify the imported copy, then check the backup key.'],
  workspace_files: ['工作区文件处理失败。请核对工作区卷的挂载、权限和可用空间。', 'Workspace file operation failed. Check volume mounts, permissions and free space.'],
  hermes_history: ['Hermes 会话处理失败。请核对目标会话存储和运行环境。', 'Hermes history failed. Check the target session store and runtime.'],
  native_history: ['实例会话处理失败。请核对目标会话存储和运行环境。', 'Instance history failed. Check the target session store and runtime.'],
};

export function restoreIssueText({ code, stage, zh, label }: LocaleProps & { code: string; stage?: string }) {
  const hint = messages[code]?.[zh ? 0 : 1];
  if (hint) return hint;
  const reason = label(code);
  if (code !== 'failed' && reason && reason !== code.replaceAll('_', ' ')) return reason;
  if (stage === 'verify_database') return zh
    ? '恢复后的数据库复核未通过。请检查目标库读取权限和数据是否有变化。'
    : 'Final database verification failed. Check read access and whether target data changed.';
  if (stage === 'verify_workspace_files') return zh
    ? '工作区复核未完成。请核对目标文件与导入副本，并检查工作区卷的读取权限。'
    : 'Workspace verification did not finish. Compare the target files with the imported copy and check volume read permissions.';
  if (stage === 'restore_workspace_files') return zh
    ? '工作区写入未完成。请检查目标卷的可用空间和写入权限。'
    : 'Workspace writes did not finish. Check target volume space and write permissions.';
  if (stage === 'readback') return zh
    ? '请先校验导入副本，再核对备份密钥和目标环境。'
    : 'Verify the imported copy, then check the backup key and target environment.';
  return zh ? '请核对环境就绪状态和恢复记录。' : 'Check environment readiness and restore history.';
}
