package chat

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"freeman/internal/apperr"
	"freeman/internal/config"
	"freeman/internal/provider"
)

// 利用者向けメッセージ。
const (
	// msgProviderNotFound はプロファイルが見つからないときの文言。
	msgProviderNotFound = "プロファイルが見つかりません。"
	// msgSyncFailed はモデル同期に失敗したときの文言。
	msgSyncFailed = "モデル一覧の取得に失敗しました。"
	// msgModelsNotSynced はモデル一覧が未取得のときの文言。
	msgModelsNotSynced = "モデル一覧が未取得です。先にモデル一覧を更新してください。"
	// msgDefaultModelNotFound は既定モデルが一覧に無いときの文言。
	msgDefaultModelNotFound = "既定モデルが一覧にありません。モデル一覧を再読み込みしてください。"
	// msgAPIKeyTooLong は API キーが長すぎるときの文言。
	msgAPIKeyTooLong = "APIキーが長すぎます。"
	// maxAPIKeyLength は API キーの最大長。
	maxAPIKeyLength = 8192
)

// ProfileModels は 1 プロファイル分のモデル一覧の表示内容。
type ProfileModels struct {
	// Name はプロファイル名。
	Name string
	// DefaultModel は選択中の既定モデル。空なら未設定。
	DefaultModel string
	// Models は models.json に保存されたモデル一覧（無効化したモデルも含む）。
	Models []provider.Model
	// Configured は models.json の取得済み有無。
	Configured bool
	// APIKeyConfigured は config.json に API キーが設定済みかを表す。
	APIKeyConfigured bool
	// APIKeyEnv は API キーのフォールバックに使う環境変数名。
	APIKeyEnv string
	// Default は default_provider に選ばれているプロファイルかを表す。
	Default bool
}

// EnabledModels は使用対象のモデルだけを返す。
func (p ProfileModels) EnabledModels() []provider.Model {
	models := make([]provider.Model, 0, len(p.Models))
	for _, model := range p.Models {
		if !model.Disabled {
			models = append(models, model)
		}
	}
	return models
}

// HasEnabledModels は使用対象のモデルがあるかを返す。
func (p ProfileModels) HasEnabledModels() bool {
	for _, model := range p.Models {
		if !model.Disabled {
			return true
		}
	}
	return false
}

// Profiles はプロファイルとモデル一覧を名前順に返す。models.json が無ければ空の一覧になる。
func (s *Service) Profiles() []ProfileModels {
	file, err := s.models.Load()
	if err != nil {
		// 壊れた models.json は空の一覧として扱い、同期で作り直させる。
		s.logger.Warn("モデル一覧を読めませんでした", "error", err)
		file = &provider.ModelsFile{Providers: map[string]provider.ProviderModels{}}
	}

	s.mu.RLock()
	defaultProvider := s.cfg.DefaultProvider
	names := make([]string, 0, len(s.cfg.Providers))
	profiles := make(map[string]config.ProviderConfig, len(s.cfg.Providers))
	for name, profile := range s.cfg.Providers {
		names = append(names, name)
		profiles[name] = profile
	}
	s.mu.RUnlock()
	slices.Sort(names)

	result := make([]ProfileModels, 0, len(names))
	for _, name := range names {
		profile := profiles[name]
		entry := file.Providers[name]
		view := ProfileModels{
			Name:             name,
			DefaultModel:     entry.DefaultModel,
			Models:           entry.Models,
			Configured:       entry.DefaultModel != "" || len(entry.Models) > 0,
			APIKeyConfigured: strings.TrimSpace(profile.APIKey) != "",
			APIKeyEnv:        profile.APIKeyEnv,
			Default:          name == defaultProvider,
		}
		if view.DefaultModel == "" {
			view.DefaultModel = s.defaultModel(name, profile)
		}
		result = append(result, view)
	}
	return result
}

// SetProviderAPIKey はプロファイルの API キーを設定し、config.json へ暗号化して保存する。
// 空文字を渡すと API キーを削除する。
func (s *Service) SetProviderAPIKey(ctx context.Context, name, key string) error {
	name = strings.TrimSpace(name)
	key = strings.TrimSpace(key)
	if len(key) > maxAPIKeyLength {
		return apperrKey(apperr.KindValidation, "session.error.api_key_too_long", msgAPIKeyTooLong, nil)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	profile, ok := s.cfg.Providers[name]
	if !ok {
		return apperrKeyArgs(apperr.KindValidation, "session.error.profile_not_found",
			msgProviderNotFound+": "+name, map[string]any{"provider": name}, nil)
	}
	previous := profile.APIKey
	if s.repos != nil && s.repos.Config != nil {
		if err := s.cfg.SetProviderAPIKey(ctx, s.repos.Config, name, key); err != nil {
			// cfg 側は SetProviderAPIKey が成功時にだけ更新するため、失敗時は元に戻す。
			profile.APIKey = previous
			s.cfg.Providers[name] = profile
			return fmt.Errorf("APIキーの保存に失敗しました: %w", err)
		}
	} else {
		profile.APIKey = key
		s.cfg.Providers[name] = profile
		if err := s.cfg.Save(); err != nil {
			profile.APIKey = previous
			s.cfg.Providers[name] = profile
			return fmt.Errorf("APIキーの保存に失敗しました: %w", err)
		}
	}
	s.logger.Info("APIキーを保存しました", "provider", name, "cleared", key == "")
	return nil
}

// DefaultSelection は新規セッションで使う既定のプロファイル・モデルと、その選択肢。
//
// 既定はプロファイルとモデルの組で 1 つだけ持つ。Options は全プロファイルの使用モデルを
// プロファイル名順に並べたもの。
type DefaultSelection struct {
	// Provider は既定プロファイル名。
	Provider string
	// Model は既定モデル ID。未設定なら空。
	Model string
	// Options は選べるプロファイルとモデルの組。
	Options []DefaultOption
}

// DefaultOption は既定モデルの選択肢 1 件。
type DefaultOption struct {
	// Index は保存時に送る値。プロファイルとモデルはサーバ側でこの添字から解決する
	// （モデル ID に / を含むため、区切り文字で連結しない）。
	Index    int
	Provider string
	ID       string
	Name     string
}

// DefaultSelection は既定のプロファイル・モデルと、選べる組を返す。
func (s *Service) DefaultSelection() DefaultSelection {
	profiles := s.Profiles()
	selection := DefaultSelection{Options: []DefaultOption{}}
	for _, profile := range profiles {
		if profile.Default {
			selection.Provider = profile.Name
			selection.Model = profile.DefaultModel
		}
		for _, model := range profile.EnabledModels() {
			selection.Options = append(selection.Options, DefaultOption{
				Index:    len(selection.Options),
				Provider: profile.Name,
				ID:       model.ID,
				Name:     model.Name,
			})
		}
	}
	// 既定が使用対象に無い（無効化・一覧から消えた）場合は先頭の組を選んでおく。
	// 画面の選択と保存内容をずらさないため、候補に無い組は表示しない。
	for _, option := range selection.Options {
		if option.Provider == selection.Provider && option.ID == selection.Model {
			return selection
		}
	}
	if len(selection.Options) == 0 {
		// モデル一覧が未取得なら選べる組は無い。プロファイルだけは案内できるよう残す。
		selection.Model = ""
		return selection
	}
	selection.Provider = selection.Options[0].Provider
	selection.Model = selection.Options[0].ID
	return selection
}

// SaveDefaultSelection は新規セッションで使う既定のプロファイルとモデルを保存する。
//
// モデルは既存のプロファイル別の既定（models.json）へ書き、プロファイルは
// config.json の default_provider を切り替える。どちらか片方だけが変わっても、
// 既定の組は default_provider 側の値から決まるため矛盾しない。
func (s *Service) SaveDefaultSelection(ctx context.Context, index int) error {
	selection := s.DefaultSelection()
	if index < 0 || index >= len(selection.Options) {
		return apperrKey(apperr.KindValidation, "session.error.default_model_not_found", msgDefaultModelNotFound, nil)
	}
	option := selection.Options[index]

	file, err := s.models.Load()
	if err != nil {
		return err
	}
	entry := file.Providers[option.Provider]
	entry.DefaultModel = option.ID
	file.Providers[option.Provider] = entry
	if err := s.models.Save(ctx, file); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.cfg.DefaultProvider
	if s.repos != nil && s.repos.Config != nil {
		if err := s.cfg.SetDefaultProvider(ctx, s.repos.Config, option.Provider); err != nil {
			s.cfg.DefaultProvider = previous
			return fmt.Errorf("既定プロファイルの保存に失敗しました: %w", err)
		}
	} else {
		s.cfg.DefaultProvider = option.Provider
		if err := s.cfg.Save(); err != nil {
			s.cfg.DefaultProvider = previous
			return fmt.Errorf("既定プロファイルの保存に失敗しました: %w", err)
		}
	}
	s.logger.Info("既定モデルを保存しました",
		"provider", option.Provider, "default_model", option.ID)
	return nil
}

// SaveModelSelection は使用するモデルを models.json へ保存する。
//
// 保存済みの既定モデルが使用対象から外れたら、先頭の使用モデルへ切り替える。
// 使用するモデルが 1 つも無ければ、そのプロファイルのモデル一覧ごと削除する
// （次の同期で一覧を取り直すまで「未取得」として扱う）。
func (s *Service) SaveModelSelection(ctx context.Context, name string, enabledIDs []string) error {
	name = strings.TrimSpace(name)
	if !s.hasProvider(name) {
		return apperrKeyArgs(apperr.KindValidation, "session.error.profile_not_found",
			msgProviderNotFound+": "+name, map[string]any{"provider": name}, nil)
	}
	file, err := s.models.Load()
	if err != nil {
		return err
	}
	entry, ok := file.Providers[name]
	if !ok || len(entry.Models) == 0 {
		return apperrKey(apperr.KindValidation, "session.error.models_not_synced", msgModelsNotSynced, nil)
	}

	known := make(map[string]bool, len(entry.Models))
	for _, model := range entry.Models {
		known[model.ID] = true
	}
	enabled := make(map[string]bool, len(enabledIDs))
	for _, id := range enabledIDs {
		id = strings.TrimSpace(id)
		if known[id] {
			enabled[id] = true
		}
	}

	if len(enabled) == 0 {
		// 使用するモデルが無くなったら一覧ごと削除する。
		if err := s.models.DeleteProvider(ctx, name); err != nil {
			return err
		}
		s.logger.Info("使用するモデルが無いためモデル一覧を削除しました", "provider", name)
		return nil
	}
	// 既定モデルが使用対象から外れたら、先頭の使用モデルへ切り替える。
	defaultModel := entry.DefaultModel
	if !enabled[defaultModel] {
		defaultModel = ""
		for _, model := range entry.Models {
			if enabled[model.ID] {
				defaultModel = model.ID
				break
			}
		}
	}

	for index := range entry.Models {
		entry.Models[index].Disabled = !enabled[entry.Models[index].ID]
	}
	entry.DefaultModel = defaultModel
	file.Providers[name] = entry
	if err := s.models.Save(ctx, file); err != nil {
		return err
	}
	s.logger.Info("モデルの利用設定を保存しました",
		"provider", name, "enabled", len(enabled), "default_model", defaultModel)
	return nil
}

// hasProvider はプロファイルが設定にあるかを返す。
func (s *Service) hasProvider(name string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.cfg.Providers[name]
	return ok
}

// SyncModels は models_url からモデル一覧を取得し、models.json と既定モデルを更新する（A23）。
//
// モデル一覧の取得はこの明示操作だけで行い、起動時には取得しない（R-WEB-15）。
func (s *Service) SyncModels(ctx context.Context, providerName string) (provider.SyncResult, error) {
	providerName = strings.TrimSpace(providerName)
	s.mu.RLock()
	if providerName == "" {
		providerName = s.cfg.DefaultProvider
	}
	profile, ok := s.cfg.Providers[providerName]
	s.mu.RUnlock()
	if !ok {
		return provider.SyncResult{}, apperrKeyArgs(apperr.KindValidation, "session.error.profile_not_found",
			msgProviderNotFound+": "+providerName, map[string]any{"provider": providerName}, nil)
	}
	if strings.TrimSpace(profile.ModelsURL) == "" && strings.TrimSpace(profile.BaseURL) == "" {
		return provider.SyncResult{}, apperrKeyArgs(apperr.KindValidation, "session.error.models_url_missing",
			fmt.Sprintf("%s の models_url が設定されていません。", providerName),
			map[string]any{"provider": providerName}, nil)
	}
	client, err := provider.NewClient(providerName, profile, provider.Options{Logger: s.logger})
	if err != nil {
		return provider.SyncResult{}, apperr.New(apperr.KindValidation, err.Error(), err)
	}
	result, err := client.SyncModels(ctx, s.models)
	if err != nil {
		detail := strings.TrimSpace(err.Error())
		message := fmt.Sprintf("%s の%s", providerName, msgSyncFailed)
		key := "session.error.sync_failed"
		args := map[string]any{"provider": providerName}
		if detail != "" {
			message = fmt.Sprintf("%s の%s %s", providerName, msgSyncFailed, detail)
			key = "session.error.sync_failed_detail"
			args["detail"] = detail
		}
		return provider.SyncResult{}, apperrKeyArgs(apperr.KindUpstream, key, message, args, err)
	}
	s.logger.Info("モデル一覧を更新しました",
		"provider", providerName, "models", len(result.Models), "default_model", result.DefaultModel)
	return result, nil
}
