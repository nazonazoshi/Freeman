import type { ConversationDTO } from "./reducer";

// POST /sessions/:id/settings へ送る前に Go 側が埋め込む設定用 DTO。
export interface SessionSettingsDTO {
  current_model_index: number;
  reasoning_effort: string;
  reasoning_levels: string[];
  model_options: Array<{
    index: number;
    provider: string;
    model_id: string;
    reasoning_levels: string[];
    vision_supported?: boolean;
  }>;
}

export interface ChatInitialData {
  conversation: ConversationDTO;
  settings: SessionSettingsDTO | null;
  session: {
    id: string;
    title: string;
    cwd: string;
    git_branch?: string;
    provider: string;
    model: string;
    subagent: boolean;
    parent_id: string;
    preset: string;
    label: string;
    rename_title: string;
  };
  max_runes: number;
  attachment_max_bytes: number;
  base_path: string;
  csrf_token: string;
}

export type { ConversationDTO };

// GET /sessions/:id/subagents の1行（第2期 §8.1）。
export interface SubagentRunDTO {
  id: string;
  async: boolean;
  name: string;
  preset?: string;
  label?: string;
  task: string;
  provider: string;
  model: string;
  status: string;
  error?: string;
  calls: number;
  started_at: string;
  ended_at?: string;
  elapsed_ms: number;
  child_session_id: string;
}

export interface SubagentsViewDTO {
  runs: SubagentRunDTO[];
  unnotified: number;
}

// GET /sessions/:id/running-sessions の1行（閲覧中のセッションを除く実行中ターン）。
export interface RunningSessionDTO {
  session_id: string;
  turn_id: string;
  title: string;
  kind: "root" | "subagent";
  provider: string;
  model: string;
  started_at: string;
}

export interface RunningSessionsViewDTO {
  sessions: RunningSessionDTO[];
}

// GET /session-menu の1行（ヘッダーの既存セッションメニュー）。
export interface SessionMenuRowDTO {
  id: string;
  title: string;
  updated_at_label: string;
}

// GET /session-menu の cwd ごとのまとまり。
export interface SessionMenuGroupDTO {
  label: string;
  path: string;
  rows: SessionMenuRowDTO[];
}

export interface SessionMenuViewDTO {
  groups: SessionMenuGroupDTO[];
}

