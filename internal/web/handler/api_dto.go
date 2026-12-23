package handler

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"freeman/internal/repository"
	"freeman/internal/web/chat"
)

// API DTO 群（§4.3〜§4.6）。repository 型は直接 JSON 化しない。

// turnDTO は GET /api/v1/turns/{id} と cancel 成功応答（§4.3）。
type turnDTO struct {
	ID        string     `json:"id"`
	SessionID string     `json:"session_id"`
	Seq       int        `json:"seq"`
	Status    string     `json:"status"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	Error     *string    `json:"error"`
	Usage     *usageDTO  `json:"usage"`
	EventsURL *string    `json:"events_url,omitempty"`
}

// usageDTO はターン DTO 内の利用量。
type usageDTO struct {
	PromptTokens     int      `json:"prompt_tokens"`
	CompletionTokens int      `json:"completion_tokens"`
	CachedTokens     int      `json:"cached_tokens"`
	CacheWriteTokens int      `json:"cache_write_tokens"`
	Cost             *float64 `json:"cost"`
	CostKnown        bool     `json:"cost_known"`
	ContextTokens    int      `json:"context_tokens"`
	ContextWindow    int      `json:"context_window"`
}

// turnDTOFrom は repository.Turn から DTO を作る。
func turnDTOFrom(turn *repository.Turn, eventsURL string) turnDTO {
	u := chat.APIUsage(turn)
	dto := turnDTO{
		ID:        turn.ID,
		SessionID: turn.SessionID,
		Seq:       turn.Seq,
		Status:    string(turn.Status),
		StartedAt: turn.StartedAt,
		EndedAt:   turn.EndedAt,
		Error:     turn.Error,
		Usage: &usageDTO{
			PromptTokens:     u.PromptTokens,
			CompletionTokens: u.CompletionTokens,
			CachedTokens:     u.CachedTokens,
			CacheWriteTokens: u.CacheWriteTokens,
			Cost:             u.Cost,
			CostKnown:        u.CostKnown,
			ContextTokens:    u.ContextTokens,
			ContextWindow:    u.ContextWindow,
		},
	}
	if eventsURL != "" {
		dto.EventsURL = &eventsURL
	}
	return dto
}

// followupDTO はスナップショット内の追記キュー 1 件（§4.5）。
type followupDTO struct {
	ID        string    `json:"id"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"created_at"`
}

// sessionSnapshotDTO は GET /api/v1/sessions/{id}（§4.5）。
type sessionSnapshotDTO struct {
	ID           string        `json:"id"`
	Title        string        `json:"title"`
	CWD          string        `json:"cwd"`
	Provider     string        `json:"provider"`
	Model        string        `json:"model"`
	Kind         string        `json:"kind"`
	Status       string        `json:"status"`
	ActiveTurnID *string       `json:"active_turn_id"`
	LatestTurn   *turnDTO      `json:"latest_turn"`
	Result       *string       `json:"result"`
	Followups    []followupDTO `json:"followups"`
	CreatedAt    time.Time     `json:"created_at"`
	UpdatedAt    time.Time     `json:"updated_at"`
}

// snapshotDTOFrom は集約素データから DTO を作る。eventsURL が空でなければターンに埋める。
func snapshotDTOFrom(snap *chat.APISnapshot, eventsURLFor func(turnID string) string) sessionSnapshotDTO {
	var active *string
	if snap.ActiveTurnID != "" {
		active = &snap.ActiveTurnID
	}
	var latest *turnDTO
	if snap.LatestTurn != nil {
		url := ""
		if eventsURLFor != nil {
			url = eventsURLFor(snap.LatestTurn.ID)
		}
		dto := turnDTOFrom(snap.LatestTurn, url)
		latest = &dto
	}
	followups := make([]followupDTO, 0, len(snap.Followups))
	for _, f := range snap.Followups {
		followups = append(followups, followupDTO{ID: f.ID, Text: f.Text, CreatedAt: f.CreatedAt})
	}
	return sessionSnapshotDTO{
		ID:           snap.ID,
		Title:        snap.Title,
		CWD:          snap.CWD,
		Provider:     snap.Provider,
		Model:        snap.Model,
		Kind:         snap.Kind,
		Status:       snap.Status,
		ActiveTurnID: active,
		LatestTurn:   latest,
		Result:       snap.Result,
		Followups:    followups,
		CreatedAt:    snap.CreatedAt,
		UpdatedAt:    snap.UpdatedAt,
	}
}

// sessionRowDTO は一覧 1 行（§4.5）。
type sessionRowDTO struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	CWD          string    `json:"cwd"`
	Provider     string    `json:"provider"`
	Model        string    `json:"model"`
	Kind         string    `json:"kind"`
	Status       string    `json:"status"`
	ActiveTurnID *string   `json:"active_turn_id"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

func rowDTOFrom(row chat.APIListRow) sessionRowDTO {
	var active *string
	if row.ActiveTurnID != "" {
		active = &row.ActiveTurnID
	}
	return sessionRowDTO{
		ID: row.ID, Title: row.Title, CWD: row.CWD, Provider: row.Provider,
		Model: row.Model, Kind: row.Kind, Status: row.Status, ActiveTurnID: active,
		CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
}

// sessionListResponse は一覧応答（§4.5）。
type sessionListResponse struct {
	Sessions   []sessionRowDTO `json:"sessions"`
	NextCursor *string         `json:"next_cursor"`
}

// messageDTO は生メッセージ 1 件（§4.5）。表示用 HTML は含めない。
type messageDTO struct {
	Seq        int       `json:"seq"`
	TurnID     *string   `json:"turn_id"`
	Role       string    `json:"role"`
	Content    string    `json:"content"`
	ToolCallID *string   `json:"tool_call_id"`
	CreatedAt  time.Time `json:"created_at"`
}

// messageDTOFrom は repository.Message から生テキスト DTO を作る。
// tool_calls_json は返さない（§4.5）。
func messageDTOFrom(m repository.Message) messageDTO {
	return messageDTO{
		Seq:        m.Seq,
		TurnID:     m.TurnID,
		Role:       m.Role,
		Content:    m.Content,
		ToolCallID: m.ToolCallID,
		CreatedAt:  m.CreatedAt,
	}
}

// messageListResponse は messages 一覧応答。
type messageListResponse struct {
	Messages []messageDTO `json:"messages"`
}

// modelsResponse は GET /api/v1/models の応答。キー・環境変数名は含めない（§4.3）。
type modelsResponse struct {
	Providers []apiProviderDTO `json:"providers"`
}

// apiProviderDTO はモデル一覧の 1 プロファイル。APIKeyConfigured / APIKeyEnv を持たない。
type apiProviderDTO struct {
	Name         string        `json:"name"`
	DefaultModel string        `json:"default_model"`
	Default      bool          `json:"default"`
	Configured   bool          `json:"configured"`
	Models       []apiModelDTO `json:"models"`
}

// apiModelDTO は provider.Model の API 用写し（キー関連フィールド無し）。
type apiModelDTO struct {
	ID               string   `json:"id"`
	Name             string   `json:"name,omitempty"`
	Protocol         string   `json:"protocol,omitempty"`
	ContextLength    int      `json:"context_length,omitempty"`
	ContextWindow    int      `json:"context_window,omitempty"`
	ReasoningEfforts []string `json:"reasoning_efforts,omitempty"`
	Disabled         bool     `json:"disabled,omitempty"`
}

func modelsResponseFrom(profiles []chat.ProfileModels) modelsResponse {
	out := modelsResponse{Providers: []apiProviderDTO{}}
	for _, p := range profiles {
		models := make([]apiModelDTO, 0, len(p.Models))
		for _, m := range p.Models {
			models = append(models, apiModelDTO{
				ID: m.ID, Name: m.Name, Protocol: m.Protocol,
				ContextLength: m.ContextLength, ContextWindow: m.ContextWindow,
				ReasoningEfforts: m.ReasoningEfforts, Disabled: m.Disabled,
			})
		}
		out.Providers = append(out.Providers, apiProviderDTO{
			Name: p.Name, DefaultModel: p.DefaultModel, Default: p.Default,
			Configured: p.Configured, Models: models,
		})
	}
	return out
}

// createSessionResponse は message 有りの作成応答（202）。
type createSessionResponse struct {
	Session sessionSnapshotDTO `json:"session"`
	Turn    turnDTO            `json:"turn"`
}

// startResponse は mode=start と followup 即開始の応答（202）。
type startResponse struct {
	SessionID string `json:"session_id"`
	TurnID    string `json:"turn_id"`
	Seq       int    `json:"seq"`
	Status    string `json:"status"`
	EventsURL string `json:"events_url"`
}

// followupQueuedResponse は followup を積んだだけの応答（202）。
type followupQueuedResponse struct {
	SessionID  string  `json:"session_id"`
	FollowupID string  `json:"followup_id"`
	Status     string  `json:"status"`
	EventsURL  *string `json:"events_url"`
}

// injectResponse は inject 成功応答（202）。
type injectResponse struct {
	SessionID string `json:"session_id"`
	TurnID    string `json:"turn_id"`
	Status    string `json:"status"`
	EventsURL string `json:"events_url"`
}

// snapshotETag は DTO JSON のハッシュから引用符付き ETag を作る。
func snapshotETag(dto sessionSnapshotDTO) (string, []byte) {
	body, err := json.Marshal(dto)
	if err != nil {
		return "", nil
	}
	sum := sha256.Sum256(body)
	return `"` + hex.EncodeToString(sum[:]) + `"`, body
}
