export type TrialSessionSource = { user_id: number; instance_id: number };
export type TrialNativeSessionSource = TrialSessionSource & { runtime: 'opencode' | 'openclaw' | 'deepseek-harness' };
export type TrialHistoryRuntime = 'hermes' | TrialNativeSessionSource['runtime'];

export const trialHistoryLabel = {
  hermes: 'Hermes', opencode: 'OpenCode', openclaw: 'OpenClaw', 'deepseek-harness': 'DeepSeek Harness',
} satisfies Record<TrialHistoryRuntime, string>;
