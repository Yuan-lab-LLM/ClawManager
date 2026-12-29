export type RestoreCheck = { kind: string; passed: boolean };

const names: Record<string, [string, string]> = {
  workspace_files: ['工作区文件', 'Workspace files'],
  session_history: ['历史会话', 'Session history'],
  instance_contents: ['实例内容', 'Instance contents'],
  team_files: ['团队工作区', 'Team workspaces'],
  skill_files: ['Skill Hub 文件', 'Skill Hub files'],
  database: ['数据库记录', 'Database records'],
};

export function checkName(kind: string, zh: boolean) {
  return names[kind]?.[zh ? 0 : 1] ?? (zh ? '其他数据' : 'Other data');
}

export function checkStatus(passed: boolean, zh: boolean) {
  return passed ? (zh ? '通过' : 'Passed') : (zh ? '未通过' : 'Failed');
}

export function checkStage(stage: string, zh: boolean) {
  if (stage === 'publish_restore_proof') return zh ? '保存恢复凭证' : 'Save restore proof';
  if (!stage.startsWith('verify_')) return;
  const name = names[stage.slice(7)]?.[zh ? 0 : 1];
  if (name) return zh ? '复核' + name : 'Verify ' + (name.startsWith('Skill') ? name : name.toLowerCase());
}
