package chat

import (
	"context"
	"strings"

	"freeman/internal/apperr"
	"freeman/internal/config"
	"freeman/internal/provider"
	"freeman/internal/reasoning"
	"freeman/internal/run"
	"freeman/internal/session"
)

// セッション設定の利用者向けメッセージ。
const (
	// msgModelNotAvailable は使用対象外のモデルを選んだときの文言。
	msgModelNotAvailable = "このモデルは使用対象に含まれていません。オプションで選択してください。"
	// msgInvalidReasoningEffort は Thinking Level が不正なときの文言。
	msgInvalidReasoningEffort = "Thinking Level の値が不正です。"
)

// Thinking Level の正しさ・モデル対応の判定は provider へ寄せる
// （設定検証・セッション画面・サブエージェント実行時で二重実装しない）。

// msgReasoningNotSupported はモデルが対応していない Thinking Level の文言。
const msgReasoningNotSupported = "このモデルではその Thinking Level を使えません。"

// NormalizeReasoningEffort は保存済みの旧値 off を auto へ寄せる（表示用）。
func NormalizeReasoningEffort(effort string) string {
	if strings.EqualFold(strings.TrimSpace(effort), "off") {
		return "auto"
	}
	return effort
}

// ReasoningLevelsFor はモデルが選べる Thinking Level 一覧を返す。
//
// モデルの対応が不明なら全候補を返す。対応が判明している場合は
// その対応レベル（none は auto と同じ意味で表示しない）に絞り込む。
// 推論に非対応のモデルは auto だけを返す。
func ReasoningLevelsFor(model *provider.Model) []string {
	candidates := []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}
	if model == nil || !model.ReasoningKnown() {
		return append([]string{"auto"}, candidates...)
	}
	if model.ReasoningSupported == nil || !*model.ReasoningSupported {
		return []string{"auto"}
	}
	if len(model.ReasoningEfforts) == 0 {
		return append([]string{"auto"}, candidates...)
	}
	levels := []string{"auto"}
	for _, effort := range model.ReasoningEfforts {
		effort = strings.ToLower(strings.TrimSpace(effort))
		if effort == "" || effort == "none" {
			continue
		}
		levels = append(levels, effort)
	}
	return levels
}

// ReasoningEffortAllowed は指定した Thinking Level がモデルで使えるかを返す。
// 対応が不明なモデルは全候補を受ける。auto/off は常に使う（送らない）。
func ReasoningEffortAllowed(model *provider.Model, effort string) bool {
	return model.ReasoningEffortAllowed(effort)
}

// SessionModelOption はセッション画面で選べるプロバイダとモデルの組。
type SessionModelOption struct {
	// Index は保存時に送る値。プロバイダとモデルはサーバ側でこの添字から解決する
	// （既定モデル選択と同じく、モデル ID に / を含むため区切り文字で連結しない）。
	Index    int
	Provider string
	Model    provider.Model
}

// SessionModels は全プロファイルで使用対象のモデルを返す。
//
// セッション画面では作成時のプロバイダに限らず、すべてのプロバイダから
// モデルを選べるようにする（SessionModelOptions を参照）。
func (s *Service) SessionModels() []SessionModelOption {
	return s.SessionModelOptions("", "")
}

// SessionModelOptions は全プロファイルの使用対象モデルを返す。
//
// providerName / currentModel を渡すと、その組が使用対象に無い場合（同期前・
// 無効化済み）だけ先頭へ「現在のモデル」として追加する。
func (s *Service) SessionModelOptions(providerName, currentModel string) []SessionModelOption {
	options := []SessionModelOption{}
	for _, profile := range s.Profiles() {
		for _, model := range profile.EnabledModels() {
			options = append(options, SessionModelOption{
				Index:    len(options),
				Provider: profile.Name,
				Model:    model,
			})
		}
	}
	if currentModel == "" {
		return options
	}
	for _, option := range options {
		if option.Provider == providerName && option.Model.ID == currentModel {
			return options
		}
	}
	current := SessionModelOption{
		Provider: providerName,
		Model:    provider.Model{ID: currentModel, Name: s.currentModelLabel()},
	}
	options = append([]SessionModelOption{current}, options...)
	// 先頭に足した分だけ添字をずらす。Index は保存時にそのまま添字として使うため、
	// 重複したままにすると画面の選択肢が同一キーになり描画できない。
	for i := range options {
		options[i].Index = i
	}
	return options
}

// SessionReasoningEffort はセッションが使う Thinking Level を返す。
func (s *Service) SessionReasoningEffort(sess *session.Session) string {
	return s.sessionConfig(sess).Agent.ReasoningEffort
}

// DefaultReasoningEffort は新規セッションが既定で使う Thinking Level を返す。
func (s *Service) DefaultReasoningEffort() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.Agent.ReasoningEffort
}

// modelInfo はプロファイルのモデル一覧から指定モデルの情報を返す。無ければ nil。
func (s *Service) modelInfo(providerName, modelID string) *provider.Model {
	file, err := s.models.Load()
	if err != nil {
		return nil
	}
	entry, ok := file.Providers[providerName]
	if !ok {
		return nil
	}
	for index := range entry.Models {
		if entry.Models[index].ID == modelID {
			return &entry.Models[index]
		}
	}
	return nil
}

// SessionContextWindow はセッションのモデルの文脈長を返す。不明なら 0。
//
// 解決順は model_overrides（セッション開始時のスナップショット）→ models.json の
// context_length / context_window → 不明。フッターの context 使用率に使う。
//
// ターン実行時の同じ解決は internal/agent の Agent.contextWindow が担う。
// 片方を変えたらもう片方も合わせること。
func (s *Service) SessionContextWindow(sess *session.Session) int {
	return s.contextWindow(s.sessionConfig(sess), sess.Provider(), sess.Model())
}

// contextWindow は設定とモデルカタログから文脈長を解決する。不明なら 0。
func (s *Service) contextWindow(cfg *config.Config, providerName, modelID string) int {
	if override, ok := cfg.ModelOverrides[modelID]; ok && override.ContextWindow > 0 {
		return override.ContextWindow
	}
	if s.models != nil {
		if length, ok := s.models.ContextLength(providerName, modelID); ok {
			return length
		}
	}
	return 0
}

// UpdateSessionSettings はセッションのプロバイダ・モデルと Thinking Level を保存する。
// プロバイダとモデルは選択肢（SessionModelOptions）の添字から解決する。
// 実行中のターンがある場合は 409 相当の ErrSessionBusy を返す。
func (s *Service) UpdateSessionSettings(
	ctx context.Context, id string, modelIndex int, effort string,
) (string, error) {
	if err := s.requireWritable(ctx, id); err != nil {
		return "", err
	}
	if _, busy := s.runs.ActiveSession(id); busy {
		return "", run.ErrSessionBusy
	}
	sess, err := s.sessions.Open(ctx, id)
	if err != nil {
		return "", sessionError(err)
	}

	options := s.SessionModelOptions(sess.Provider(), sess.Model())
	if modelIndex < 0 || modelIndex >= len(options) {
		return "", apperrKey(apperr.KindValidation, "session.error.model_not_available", msgModelNotAvailable, nil)
	}
	option := options[modelIndex]
	providerName, modelName := option.Provider, option.Model.ID
	if modelName == "" {
		return "", apperrKey(apperr.KindValidation, "session.error.model_not_configured", msgModelNotConfigured, nil)
	}
	if providerName != sess.Provider() || modelName != sess.Model() {
		if err := s.sessions.UpdateProviderModel(ctx, id, providerName, modelName); err != nil {
			return "", err
		}
		sess, err = s.sessions.Open(ctx, id)
		if err != nil {
			return "", err
		}
	}

	effort = strings.ToLower(strings.TrimSpace(effort))
	if !reasoning.Valid(effort) {
		return "", apperrKey(apperr.KindValidation, "session.error.reasoning_invalid", msgInvalidReasoningEffort, nil)
	}
	if modelInfo := s.modelInfo(providerName, modelName); !ReasoningEffortAllowed(modelInfo, effort) {
		return "", apperrKey(apperr.KindValidation, "session.error.reasoning_not_supported", msgReasoningNotSupported, nil)
	}
	if err := sess.SetReasoningEffort(ctx, effort); err != nil {
		return "", err
	}
	return id, nil
}
