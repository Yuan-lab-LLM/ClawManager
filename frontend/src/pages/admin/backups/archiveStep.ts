export type SwitchTarget = { name: string; run: string; job: string };

const stages: Record<string, [string, string]> = {
  binding: ['核对归档批次与当前环境', 'Match the archive to this site'],
  volumes: ['检查存储卷绑定', 'Check volume bindings'],
  admission: ['检查旧环境凭证和停写状态', 'Check archived site identity and stopped workloads'],
  database: ['检查恢复库连接和版本', 'Check the target database connection and version'],
  empty_database: ['确认当前恢复库为空', 'Check that the target database is empty'],
  empty_volumes: ['检查当前工作区和技能库是否为空', 'Check for empty target workspaces and skills'],
  skills: ['核对归档技能库', 'Verify archived skills'],
  package: ['读取并校验原备份包', 'Read and verify the original backup'],
  workspace: ['核对归档工作区', 'Verify archived workspaces'],
  teams: ['检查团队凭据', 'Check team credentials'],
  simulation: ['模拟环境切换', 'Simulate the switch'],
  pause: ['暂停管理入口', 'Pause management access'],
  handoff: ['恢复团队凭据', 'Restore team credentials'],
  startup: ['启动归档环境', 'Start the archived site'],
};

export function archiveStep(stage: string | undefined, zh: boolean) {
  return stage && Object.hasOwn(stages, stage) ? stages[stage][zh ? 0 : 1] : '';
}
