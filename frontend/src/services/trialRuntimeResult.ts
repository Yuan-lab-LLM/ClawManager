import api from './api';

export interface TrialRestoredSession {
  id: string;
  title?: string;
  parent_id?: string;
  native_path?: string;
  project_path?: string;
  agent?: string;
}

export interface TrialRestoredInstance {
  instance_id: number;
  name: string;
  runtime: string;
  mode: string;
  site_workspace?: boolean;
  workspace_path?: string;
  workspace_entries?: number;
  sessions?: TrialRestoredSession[];
}

export async function getTrialRuntimeResult(signal?: AbortSignal) {
  const { data } = await api.get<{
    backup_id: string;
    restore_run_id?: string;
    instances: TrialRestoredInstance[];
    team?: { team_id: number; name: string };
    teams?: { team_id: number; name: string }[];
    ai_gateway?: boolean;
    skill_hub?: boolean;
    resources?: boolean;
  }>('/trial-runtime/result', { signal });
  return data;
}

export function canOpenRestoredSessionDirectly(instance: Pick<TrialRestoredInstance, 'runtime' | 'mode'>, session: TrialRestoredSession) {
  return instance.mode === 'lite' && (instance.runtime === 'hermes' || (instance.runtime === 'opencode' && !!session.native_path));
}
