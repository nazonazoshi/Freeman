package provider

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"freeman/internal/db"
	"freeman/internal/reasoning"
)

// models.json の保存先と形式。
const (
	// ModelsFileName は $FREEMAN_HOME に置くモデル一覧キャッシュ。
	ModelsFileName = "models.json"
	// modelsFileVersion は models.json の形式バージョン。
	modelsFileVersion = 1
	// modelsFileMode は models.json の権限。
	modelsFileMode fs.FileMode = 0o600
	// maxModelsBodyBytes はモデル一覧として読む上限。
	maxModelsBodyBytes = 8 << 20
	// tokensPerMillion は単価を 100 万トークンあたりへ揃えるための係数。
	tokensPerMillion = 1_000_000
)

// Model はモデル一覧の 1 件。
type Model struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	// Protocol はモデル単位のプロトコル（openai-chat / openai-responses / 対応外の名前）。
	// 空ならプロファイルの protocol を既定として使う（モデル単位プロトコル計画書 §4.1）。
	Protocol string `json:"protocol,omitempty"`
	// ContextLength は models_url の context_length。文脈長の表示に使う。コンパクションは
	// 初期版では実装しないため、閾値計算には使わない（§4.11）。
	ContextLength int `json:"context_length,omitempty"`
	// ContextWindow は models_url の context_window。context_length が無い場合の代替。
	ContextWindow int `json:"context_window,omitempty"`
	// Pricing は 100 万トークンあたりの単価（USD）。取得できなければ nil。
	Pricing *Pricing `json:"pricing,omitempty"`
	// Disabled はオプション画面で使用対象から外されたモデルを表す。
	Disabled bool `json:"disabled,omitempty"`
	// ReasoningEfforts はモデルが受け付ける Thinking Level（例: low / high / max）。
	// nil なら不明（モデル一覧に情報が無い）。空でないときだけ意味を持つ。
	ReasoningEfforts []string `json:"reasoning_efforts,omitempty"`
	// ReasoningSupported は推論対応が判明しているかを表す。
	// nil なら不明、true なら対応する（ReasoningEfforts が候補）、
	// false なら対応しない（Thinking Level は送れない）。
	ReasoningSupported *bool `json:"reasoning_supported,omitempty"`
	// VisionSupported は画像入力（vision）対応が判明しているかを表す。
	// nil なら不明、true なら対応する、false なら対応しない（画像 part を送れない）。
	VisionSupported *bool `json:"vision_supported,omitempty"`
}

// ReasoningKnown は推論対応（対応レベル一覧）が判明しているかを返す。
func (m Model) ReasoningKnown() bool {
	return m.ReasoningSupported != nil
}

// VisionKnown は画像入力（vision）対応が判明しているかを返す。
func (m Model) VisionKnown() bool {
	return m.VisionSupported != nil
}

// VisionAllowed はそのモデルへ画像 part を送ってよいかを返す。
//
// 対応が不明（nil）なら許可する（推論対応と同じ扱い。プロバイダ側の判定に任せる）。
// 対応が判明しているとき、true なら許可、false なら拒否する。
func (m *Model) VisionAllowed() bool {
	if m == nil || m.VisionSupported == nil {
		return true
	}
	return *m.VisionSupported
}

// ReasoningEffortAllowed は指定した Thinking Level がモデルで使えるかを返す。
// 判定は reasoning パッケージへ寄せる（設定検証・セッション画面・実行時と共有）。
func (m *Model) ReasoningEffortAllowed(effort string) bool {
	if m == nil {
		return reasoning.Allowed(effort, false, false, nil)
	}
	supported := m.ReasoningSupported != nil && *m.ReasoningSupported
	return reasoning.Allowed(effort, m.ReasoningKnown(), supported, m.ReasoningEfforts)
}

// Pricing はモデル単価（USD / 100 万トークン）。
type Pricing struct {
	Input       float64 `json:"input"`
	CachedInput float64 `json:"cached_input"`
	CacheWrite  float64 `json:"cache_write"`
	Output      float64 `json:"output"`
}

// ModelsFile は models.json の内容。
type ModelsFile struct {
	Version   int                       `json:"version"`
	UpdatedAt time.Time                 `json:"updated_at"`
	Providers map[string]ProviderModels `json:"providers"`
}

// ProviderModels は 1 プロファイル分のモデル一覧と既定モデル。
type ProviderModels struct {
	ModelsURL    string  `json:"models_url,omitempty"`
	DefaultModel string  `json:"default_model,omitempty"`
	Models       []Model `json:"models"`
}

// ModelsStore は $FREEMAN_HOME/models.json の読み書き。
//
// 起動時には取得せず、SyncModels（明示操作）だけが書き込む（R-WEB-15）。
//
// 単価の解決（Pricing）はモデル呼び出しごとに走るため、ファイルの更新時刻とサイズを
// 目印に内容をキャッシュする。Save は書き込み直後にキャッシュを差し替えるので、
// このプロセスが書いた内容は必ず次の読み込みへ反映される。
type ModelsStore struct {
	path string
	// db が非 nil なら SQLite を保存先とし、ファイルは読まない。
	db *sql.DB

	mu     sync.Mutex
	cached *modelsCache
}

// modelsCache は models.json の 1 世代分の内容。
//
// 解析済みの値ではなくファイル内容を保持する。Load の戻り値を呼び出し側が書き換えても
// キャッシュへ影響せず、呼び出しごとに独立した値を返せる。
type modelsCache struct {
	modTime time.Time
	size    int64
	data    []byte
}

// NewModelsStore は home 配下の models.json を扱うストアを返す。
func NewModelsStore(home string) *ModelsStore {
	return &ModelsStore{path: filepath.Join(home, ModelsFileName)}
}

// NewModelsStoreDB は SQLite を保存先とするストアを返す。
// テーブル（provider_models / models）はマイグレーション済みである前提。
func NewModelsStoreDB(database *sql.DB) *ModelsStore {
	return &ModelsStore{db: database}
}

// Path は models.json の絶対パスを返す。
func (s *ModelsStore) Path() string { return s.path }

// Load は保存済みのモデル一覧を読み込む。存在しなければ空の内容を返す。
// db が非 nil の場合は SQLite から読む。
//
// 参照系 API（Entry/Pricing など）が ctx を受け取らないため、表示・既定値のフォールバック用の
// 読み込みはプロセス寿命の文脈で行う。
func (s *ModelsStore) Load() (*ModelsFile, error) {
	return s.load(context.Background())
}

func (s *ModelsStore) load(ctx context.Context) (*ModelsFile, error) {
	if s.db != nil {
		return s.loadDB(ctx)
	}
	data, err := s.read()
	if err != nil {
		return nil, err
	}
	if data == nil {
		return emptyModelsFile(), nil
	}
	var file ModelsFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("モデル一覧の解析に失敗しました: %s: %w", s.path, err)
	}
	if file.Providers == nil {
		file.Providers = map[string]ProviderModels{}
	}
	return &file, nil
}

// loadDB は provider_models / models を読んで ModelsFile を組み立てる。
// 行が 0 件なら空の ModelsFile を返す。
func (s *ModelsStore) loadDB(ctx context.Context) (*ModelsFile, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT provider, models_url, default_model, fetched_at FROM provider_models`)
	if err != nil {
		return nil, fmt.Errorf("モデル一覧の読み込みに失敗しました: %w", err)
	}
	defer func() { _ = rows.Close() }()

	type providerRow struct {
		name         string
		modelsURL    string
		defaultModel string
		fetchedAt    time.Time
	}
	var providers []providerRow
	for rows.Next() {
		var row providerRow
		var modelsURL, defaultModel sql.NullString
		var fetchedAt string
		if err := rows.Scan(&row.name, &modelsURL, &defaultModel, &fetchedAt); err != nil {
			return nil, fmt.Errorf("モデル一覧の読み込みに失敗しました: %w", err)
		}
		row.modelsURL = modelsURL.String
		row.defaultModel = defaultModel.String
		if fetchedAt != "" {
			parsed, err := db.ParseTime(fetchedAt)
			if err != nil {
				return nil, fmt.Errorf("モデル一覧の取得時刻の解析に失敗しました: %w", err)
			}
			row.fetchedAt = parsed
		}
		providers = append(providers, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("モデル一覧の読み込みに失敗しました: %w", err)
	}
	// 接続を解放してから続けて読めるよう、行を閉じる。
	_ = rows.Close()

	if len(providers) == 0 {
		return emptyModelsFile(), nil
	}

	file := &ModelsFile{
		Version:   modelsFileVersion,
		Providers: make(map[string]ProviderModels, len(providers)),
	}
	for _, row := range providers {
		if row.fetchedAt.After(file.UpdatedAt) {
			file.UpdatedAt = row.fetchedAt
		}
		models, err := s.loadModelsDB(ctx, row.name)
		if err != nil {
			return nil, err
		}
		file.Providers[row.name] = ProviderModels{
			ModelsURL:    row.modelsURL,
			DefaultModel: row.defaultModel,
			Models:       models,
		}
	}
	return file, nil
}

// loadModelsDB は 1 プロバイダ分のモデルを ordinal 順に読む。
func (s *ModelsStore) loadModelsDB(ctx context.Context, provider string) ([]Model, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT model_id, name, protocol, context_length, context_window,
			pricing_input, pricing_cached_input, pricing_cache_write, pricing_output,
			reasoning_efforts, reasoning_supported, vision_supported, disabled
		FROM models WHERE provider = ? ORDER BY ordinal`, provider)
	if err != nil {
		return nil, fmt.Errorf("モデル一覧の読み込みに失敗しました: %w", err)
	}
	defer func() { _ = rows.Close() }()

	models := []Model{}
	for rows.Next() {
		var model Model
		var name, protocol, reasoningEfforts sql.NullString
		var contextLength, contextWindow sql.NullInt64
		var pricingInput, pricingCachedInput, pricingCacheWrite, pricingOutput sql.NullFloat64
		var reasoningSupported, visionSupported sql.NullInt64
		var disabled int64
		if err := rows.Scan(&model.ID, &name, &protocol, &contextLength, &contextWindow,
			&pricingInput, &pricingCachedInput, &pricingCacheWrite, &pricingOutput,
			&reasoningEfforts, &reasoningSupported, &visionSupported, &disabled); err != nil {
			return nil, fmt.Errorf("モデル一覧の読み込みに失敗しました: %w", err)
		}
		model.Name = name.String
		model.Protocol = protocol.String
		model.ContextLength = int(contextLength.Int64)
		model.ContextWindow = int(contextWindow.Int64)
		if pricingInput.Valid || pricingCachedInput.Valid || pricingCacheWrite.Valid || pricingOutput.Valid {
			model.Pricing = &Pricing{
				Input:       pricingInput.Float64,
				CachedInput: pricingCachedInput.Float64,
				CacheWrite:  pricingCacheWrite.Float64,
				Output:      pricingOutput.Float64,
			}
		}
		if reasoningEfforts.Valid && reasoningEfforts.String != "" {
			var efforts []string
			if err := json.Unmarshal([]byte(reasoningEfforts.String), &efforts); err != nil {
				return nil, fmt.Errorf("モデル一覧の推論レベル解析に失敗しました: %w", err)
			}
			model.ReasoningEfforts = efforts
		}
		if reasoningSupported.Valid {
			supported := reasoningSupported.Int64 != 0
			model.ReasoningSupported = &supported
		}
		if visionSupported.Valid {
			supported := visionSupported.Int64 != 0
			model.VisionSupported = &supported
		}
		model.Disabled = disabled != 0
		models = append(models, model)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("モデル一覧の読み込みに失敗しました: %w", err)
	}
	return models, nil
}

// saveDB は provider_models / models を 1 トランザクションで全て置き換える。
// 呼び出し側は「Load→1プロバイダだけ書き換え→Save」の形なので、Load 後の間に
// 他プロバイダが更新されても消さないよう、保存直前に DB の現行内容を読み直して
// 差分だけを上書きする（file に含まれるプロバイダが正、含まれないものは DB を保持）。
func (s *ModelsStore) saveDB(ctx context.Context, file *ModelsFile) error {
	if current, err := s.loadDB(ctx); err == nil {
		for name, entry := range current.Providers {
			if _, ok := file.Providers[name]; !ok {
				file.Providers[name] = entry
			}
		}
	}
	fetchedAt := file.UpdatedAt
	if fetchedAt.IsZero() {
		fetchedAt = time.Now().UTC()
	}
	fetchedAtText := db.FormatTime(fetchedAt)

	names := make([]string, 0, len(file.Providers))
	for name := range file.Providers {
		names = append(names, name)
	}
	slices.Sort(names)

	return db.WithTx(ctx, s.db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM models`); err != nil {
			return fmt.Errorf("モデル一覧の削除に失敗しました: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM provider_models`); err != nil {
			return fmt.Errorf("モデル一覧の削除に失敗しました: %w", err)
		}
		for _, name := range names {
			entry := file.Providers[name]
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO provider_models(provider, models_url, default_model, fetched_at) VALUES (?, ?, ?, ?)`,
				name, entry.ModelsURL, entry.DefaultModel, fetchedAtText); err != nil {
				return fmt.Errorf("モデル一覧の保存に失敗しました: %w", err)
			}
			for ordinal, model := range entry.Models {
				if err := insertModelDB(ctx, tx, name, model, ordinal); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// insertModelDB は models へ 1 件を挿入する。重複モデルIDは後勝ち（上書き）する。
func insertModelDB(ctx context.Context, tx *sql.Tx, provider string, model Model, ordinal int) error {
	var pricingInput, pricingCachedInput, pricingCacheWrite, pricingOutput sql.NullFloat64
	if model.Pricing != nil {
		pricingInput = sql.NullFloat64{Float64: model.Pricing.Input, Valid: true}
		pricingCachedInput = sql.NullFloat64{Float64: model.Pricing.CachedInput, Valid: true}
		pricingCacheWrite = sql.NullFloat64{Float64: model.Pricing.CacheWrite, Valid: true}
		pricingOutput = sql.NullFloat64{Float64: model.Pricing.Output, Valid: true}
	}
	var reasoningEfforts sql.NullString
	if model.ReasoningEfforts != nil {
		data, err := json.Marshal(model.ReasoningEfforts)
		if err != nil {
			return fmt.Errorf("モデル一覧の推論レベルの変換に失敗しました: %w", err)
		}
		reasoningEfforts = sql.NullString{String: string(data), Valid: true}
	}
	var reasoningSupported sql.NullInt64
	if model.ReasoningSupported != nil {
		supported := int64(0)
		if *model.ReasoningSupported {
			supported = 1
		}
		reasoningSupported = sql.NullInt64{Int64: supported, Valid: true}
	}
	var visionSupported sql.NullInt64
	if model.VisionSupported != nil {
		supported := int64(0)
		if *model.VisionSupported {
			supported = 1
		}
		visionSupported = sql.NullInt64{Int64: supported, Valid: true}
	}
	disabled := int64(0)
	if model.Disabled {
		disabled = 1
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO models(provider, model_id, name, protocol, context_length, context_window,
			pricing_input, pricing_cached_input, pricing_cache_write, pricing_output,
			reasoning_efforts, reasoning_supported, vision_supported, disabled, ordinal)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(provider, model_id) DO UPDATE SET
			name = excluded.name, protocol = excluded.protocol,
			context_length = excluded.context_length, context_window = excluded.context_window,
			pricing_input = excluded.pricing_input, pricing_cached_input = excluded.pricing_cached_input,
			pricing_cache_write = excluded.pricing_cache_write, pricing_output = excluded.pricing_output,
			reasoning_efforts = excluded.reasoning_efforts, reasoning_supported = excluded.reasoning_supported,
			vision_supported = excluded.vision_supported,
			disabled = excluded.disabled, ordinal = excluded.ordinal`,
		provider, model.ID, model.Name, model.Protocol, model.ContextLength, model.ContextWindow,
		pricingInput, pricingCachedInput, pricingCacheWrite, pricingOutput,
		reasoningEfforts, reasoningSupported, visionSupported, disabled, ordinal); err != nil {
		return fmt.Errorf("モデル一覧の保存に失敗しました: %w", err)
	}
	return nil
}

// emptyModelsFile は存在しない models.json を読んだときの内容を返す。
func emptyModelsFile() *ModelsFile {
	return &ModelsFile{Version: modelsFileVersion, Providers: map[string]ProviderModels{}}
}

// read は models.json の内容を返す。存在しなければ nil を返す。
//
// 更新時刻とサイズが前回と同じなら、その内容をそのまま返す。更新時刻の粒度より短い
// 間隔で外部から書き換えられた場合は古い内容を返しうるが、Save は必ずキャッシュを
// 差し替えるため、このプロセスが書いた内容は常に反映される。
func (s *ModelsStore) read() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readLocked()
}

// readLocked は s.mu を保持した状態で models.json を読む。
//
// stat から ReadFile までをロック内に入れ、Save の rename と重ならないようにする。
// Windows では読み込み中のファイルを rename で置き換えられない（Access is denied）。
func (s *ModelsStore) readLocked() ([]byte, error) {
	info, err := os.Stat(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		s.cached = nil
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("モデル一覧の読み込みに失敗しました: %s: %w", s.path, err)
	}
	if s.cached != nil && s.cached.size == info.Size() && s.cached.modTime.Equal(info.ModTime()) {
		return s.cached.data, nil
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return nil, fmt.Errorf("モデル一覧の読み込みに失敗しました: %s: %w", s.path, err)
	}
	s.cached = &modelsCache{modTime: info.ModTime(), size: info.Size(), data: data}
	return data, nil
}

// Save は models.json を 0600 で原子的に書き換える。
// db が非 nil の場合は SQLite を全置換する。
func (s *ModelsStore) Save(ctx context.Context, file *ModelsFile) error {
	if file == nil {
		return fmt.Errorf("モデル一覧が nil です")
	}
	if s.db != nil {
		if file.Providers == nil {
			file.Providers = map[string]ProviderModels{}
		}
		return s.saveDB(ctx, file)
	}
	if file.Providers == nil {
		file.Providers = map[string]ProviderModels{}
	}
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return fmt.Errorf("モデル一覧の JSON 変換に失敗しました: %w", err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(s.path)
	// 一時ファイルの作成から rename・キャッシュ更新までをロック内に入れる。
	// 読み込み（readLocked）と重なると、Windows では rename が Access is denied になる。
	s.mu.Lock()
	defer s.mu.Unlock()
	temp, err := os.CreateTemp(dir, filepath.Base(s.path)+".tmp*")
	if err != nil {
		return fmt.Errorf("モデル一覧の一時ファイルを作成できませんでした: %s: %w", dir, err)
	}
	tempPath := temp.Name()
	defer func() {
		// rename 後の削除は失敗するだけなので無視する。
		_ = os.Remove(tempPath)
	}()
	if err := temp.Chmod(modelsFileMode); err != nil {
		_ = temp.Close()
		return fmt.Errorf("モデル一覧の権限を設定できませんでした: %s: %w", tempPath, err)
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return fmt.Errorf("モデル一覧の書き込みに失敗しました: %s: %w", tempPath, err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("モデル一覧のクローズに失敗しました: %s: %w", tempPath, err)
	}
	if err := os.Rename(tempPath, s.path); err != nil {
		return fmt.Errorf("モデル一覧の置き換えに失敗しました: %s: %w", s.path, err)
	}
	s.rememberLocked(data)
	return nil
}

// rememberLocked は保存した内容をキャッシュへ載せる。s.mu を保持している前提。
//
// 書き込み直後のファイルの更新時刻とサイズを目印にするため、stat できない場合は
// キャッシュを捨てて次の読み込みに任せる。
func (s *ModelsStore) rememberLocked(data []byte) {
	info, err := os.Stat(s.path)
	if err != nil {
		s.cached = nil
		return
	}
	s.cached = &modelsCache{modTime: info.ModTime(), size: info.Size(), data: data}
}

// DeleteProvider は 1 プロファイル分のモデル一覧と既定モデルを削除する。
//
// DB 保存時は Save の「file に無いプロバイダは DB を保持する」補完に消されないよう、
// その場で provider_models / models の行を消す。ファイル保存時は models.json を
// 読み直して当該分だけ消して書き戻す。
func (s *ModelsStore) DeleteProvider(ctx context.Context, provider string) error {
	if s.db != nil {
		return db.WithTx(ctx, s.db, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `DELETE FROM models WHERE provider = ?`, provider); err != nil {
				return fmt.Errorf("モデル一覧の削除に失敗しました: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM provider_models WHERE provider = ?`, provider); err != nil {
				return fmt.Errorf("モデル一覧の削除に失敗しました: %w", err)
			}
			return nil
		})
	}
	file, err := s.load(ctx)
	if err != nil {
		return err
	}
	if _, ok := file.Providers[provider]; !ok {
		return nil
	}
	delete(file.Providers, provider)
	return s.Save(ctx, file)
}

// Entry はプロファイルの保存内容を返す。
func (s *ModelsStore) Entry(provider string) (ProviderModels, bool) {
	file, err := s.Load()
	if err != nil {
		return ProviderModels{}, false
	}
	entry, ok := file.Providers[provider]
	return entry, ok
}

// ModelProtocols はプロファイル分のモデル ID → protocol 一覧を返す。
//
// protocol が空のモデルは含めない（プロファイル既定へのフォールバックが効く）。
// エントリが無ければ nil を返す。
func (s *ModelsStore) ModelProtocols(provider string) map[string]string {
	if s == nil {
		return nil
	}
	entry, ok := s.Entry(provider)
	if !ok {
		return nil
	}
	var protocols map[string]string
	for _, model := range entry.Models {
		if model.Protocol == "" {
			continue
		}
		if protocols == nil {
			protocols = map[string]string{}
		}
		protocols[model.ID] = model.Protocol
	}
	return protocols
}

// Pricing はモデル単価を返す。models.json に単価が無ければ ok=false（コストは不明）。
func (s *ModelsStore) Pricing(provider, model string) (*Pricing, bool) {
	entry, ok := s.Entry(provider)
	if !ok {
		return nil, false
	}
	for _, candidate := range entry.Models {
		if candidate.ID != model || candidate.Pricing == nil {
			continue
		}
		pricing := *candidate.Pricing
		return &pricing, true
	}
	return nil, false
}

// ModelVision はモデルの画像入力（vision）対応を返す。
//
// 一覧にモデルが無い・情報が無い場合（ok=false）は不明として扱い、
// ビジョンゲートを回避しない（推論対応の Pricing / ContextLength と同じ考え方）。
func (s *ModelsStore) ModelVision(provider, model string) (vision *bool, ok bool) {
	entry, ok := s.Entry(provider)
	if !ok {
		return nil, false
	}
	for _, candidate := range entry.Models {
		if candidate.ID != model {
			continue
		}
		return candidate.VisionSupported, true
	}
	return nil, false
}

// ContextLength はモデルの文脈長を返す。models.json に無ければ ok=false。
//
// context_length を優先し、無ければ context_window を使う。
func (s *ModelsStore) ContextLength(provider, model string) (int, bool) {
	entry, ok := s.Entry(provider)
	if !ok {
		return 0, false
	}
	for _, candidate := range entry.Models {
		if candidate.ID != model {
			continue
		}
		if length := candidate.ContextLength; length > 0 {
			return length, true
		}
		if length := candidate.ContextWindow; length > 0 {
			return length, true
		}
	}
	return 0, false
}

// DefaultModel は保存済みの既定モデルを返す。無ければ ok=false。
func (s *ModelsStore) DefaultModel(provider string) (string, bool) {
	entry, ok := s.Entry(provider)
	if !ok || entry.DefaultModel == "" {
		return "", false
	}
	return entry.DefaultModel, true
}

// SyncResult はモデル同期の結果。
type SyncResult struct {
	Provider       string
	ModelsURL      string
	Models         []Model
	DefaultModel   string
	DefaultChanged bool
	FetchedAt      time.Time
}

// SyncModels は models_url からモデル一覧を取得し、既定モデルを決めて models.json へ保存する。
//
// 既定モデルは config の default_model → 保存済みの既定（一覧に残っている場合）→
// 一覧の先頭 の順で決める（§4.5.1 / A23）。一覧の並び順は応答のまま保つ。
func (c *Client) SyncModels(ctx context.Context, store *ModelsStore) (SyncResult, error) {
	if store == nil {
		return SyncResult{}, newError("モデル一覧の保存先が未設定です", nil)
	}
	models, err := c.Models(ctx)
	if err != nil {
		return SyncResult{}, err
	}
	file, err := store.load(ctx)
	if err != nil {
		return SyncResult{}, err
	}
	previousEntry := file.Providers[c.name]
	previous := previousEntry.DefaultModel
	hadPrevious := len(previousEntry.Models) > 0
	preserveDisabled(previousEntry.Models, models)
	defaultModel, changed := resolveDefaultModel(c.profile.DefaultModel, previous, models)
	if !hasEnabledModel(models, defaultModel) {
		if first := firstEnabledModel(models); first != "" {
			defaultModel, changed = first, first != previous
		}
	}
	// 初回同期時（キャッシュが無いとき）は、すべてのモデルを未使用にする。
	// 既定モデルはプロバイダを超えた別概念のため、ここで自動的に使用済みにはしない。
	if !hadPrevious {
		for index := range models {
			models[index].Disabled = true
		}
	}

	fetchedAt := time.Now().UTC()
	file.Version = modelsFileVersion
	file.UpdatedAt = fetchedAt
	file.Providers[c.name] = ProviderModels{
		ModelsURL:    c.modelsURL(),
		DefaultModel: defaultModel,
		Models:       models,
	}
	if err := store.Save(ctx, file); err != nil {
		return SyncResult{}, err
	}
	return SyncResult{
		Provider:       c.name,
		ModelsURL:      c.modelsURL(),
		Models:         models,
		DefaultModel:   defaultModel,
		DefaultChanged: changed,
		FetchedAt:      fetchedAt,
	}, nil
}

// preserveDisabled は前回の一覧で無効にしたモデルを、新しい一覧の同じ ID へ引き継ぐ。
func preserveDisabled(previous, models []Model) {
	disabled := make(map[string]bool, len(previous))
	for _, model := range previous {
		if model.Disabled {
			disabled[model.ID] = true
		}
	}
	for index := range models {
		models[index].Disabled = disabled[models[index].ID]
	}
}

// hasEnabledModel は対象のモデルが一覧にあり、無効化されていないかを返す。
func hasEnabledModel(models []Model, id string) bool {
	for _, model := range models {
		if model.ID == id {
			return !model.Disabled
		}
	}
	return false
}

// firstEnabledModel は無効化されていない先頭のモデル ID を返す。
func firstEnabledModel(models []Model) string {
	for _, model := range models {
		if !model.Disabled {
			return model.ID
		}
	}
	return ""
}

// resolveDefaultModel は既定モデルと、保存値を更新すべきかを返す。
func resolveDefaultModel(configured, previous string, models []Model) (string, bool) {
	if configured != "" {
		return configured, configured != previous
	}
	if previous != "" && hasModel(models, previous) {
		return previous, false
	}
	first := models[0].ID
	return first, first != previous
}

// hasModel は一覧にモデル ID が含まれるかを返す。
func hasModel(models []Model, id string) bool {
	for _, model := range models {
		if model.ID == id {
			return true
		}
	}
	return false
}

// Models は models_url からモデル一覧を取得する（R-WEB-15）。
// 一覧は保存せず、429/5xx・接続失敗だけを再試行する。
func (c *Client) Models(ctx context.Context) ([]Model, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	url := c.modelsURL()
	retries := 0
	for {
		models, err := c.fetchModels(ctx, url)
		if err == nil {
			return models, nil
		}
		failure, ok := errors.AsType[*attemptError](err)
		if !ok || !failure.retryable {
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, contextError(ctx)
		}
		if retries >= c.retry.RequestMaxRetries {
			return nil, err
		}
		retries++
		wait := backoff(c.retry, retries, failure.retryAfter)
		c.logger.Warn("モデル一覧の取得を再試行します",
			"provider", c.name, "retry", retries, "wait", wait.String())
		if err := sleepContext(ctx, wait); err != nil {
			return nil, contextError(ctx)
		}
	}
}

// fetchModels はモデル一覧を 1 回取得する。
func (c *Client) fetchModels(ctx context.Context, url string) ([]Model, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, newError("モデル一覧の HTTP リクエストを作成できませんでした", err)
	}
	c.applyHeaders(httpReq, "application/json")
	c.debugRequest("models", httpReq, nil)

	resp, err := c.send(httpReq, "models")
	if err != nil {
		if failure, ok := errors.AsType[*attemptError](err); ok {
			if c.apiKey == "" && (failure.status == http.StatusUnauthorized || failure.status == http.StatusForbidden) {
				failure.err = annotateMissingAPIKeyHint(failure.err)
			}
		}
		return nil, err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			c.logger.Debug("モデル一覧の応答クローズに失敗しました", "provider", c.name, "error", closeErr)
		}
	}()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxModelsBodyBytes+1))
	if err != nil {
		return nil, &attemptError{
			stage:     stageRequest,
			retryable: true,
			err:       newError("モデル一覧の読み取りに失敗しました", err),
		}
	}
	if len(raw) > maxModelsBodyBytes {
		return nil, newError("モデル一覧が大きすぎます", nil)
	}
	c.debugResponse("models", resp.StatusCode, resp.Header.Get("Content-Type"), raw)

	models, err := parseModels(raw)
	if err != nil {
		return nil, err
	}
	if len(models) == 0 {
		return nil, newError("models_url の応答にモデルがありません", nil)
	}
	return models, nil
}

// annotateMissingAPIKeyHint は API キー未設定の 401 / 403 エラーへ設定案内のヒントを足す。
func annotateMissingAPIKeyHint(err error) error {
	providerErr, ok := err.(*Error)
	if !ok {
		return err
	}
	hint := "API キーが未設定のため取得できませんでした。API キーを設定してください"
	message := providerErr.Message
	if message == "" {
		message = hint
	} else {
		message += "。" + hint
	}
	return newError(message, providerErr.Err)
}

// modelsURL はプロファイルの models_url を返す。省略時は base_url + "/models"。
// Gemini は既定 pageSize が 50 のため、取りこぼしを避けるよう pageSize=1000 を付ける。
func (c *Client) modelsURL() string {
	if profileURL := strings.TrimSpace(c.profile.ModelsURL); profileURL != "" {
		return profileURL
	}
	if c.protocol == protocolGemini {
		return c.baseURL + modelsEndpoint + "?pageSize=1000"
	}
	return c.baseURL + modelsEndpoint
}

// parseModels は models_url の応答を Model の並びへ変換する。
// {"data":[...]} / {"models":[...]} / 配列 のいずれかを受け付ける。
func parseModels(body []byte) ([]Model, error) {
	entries, err := modelEntries(body)
	if err != nil {
		return nil, err
	}
	models := make([]Model, 0, len(entries))
	for _, entry := range entries {
		record, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		id := stringField(record, "id")
		if id == "" {
			id = stringField(record, "model")
		}
		name := stringField(record, "name")
		// Gemini ネイティブ API の /models は id を持たず name="models/<id>"・displayName を返す。
		if id == "" {
			if trimmed, ok := strings.CutPrefix(name, "models/"); ok && trimmed != "" {
				id = trimmed
				name = stringField(record, "displayName")
			}
		}
		if id == "" {
			continue
		}
		model := Model{ID: id, Name: name}
		if value, ok := intField(record, "context_length"); ok && value > 0 {
			model.ContextLength = value
		}
		if value, ok := intField(record, "context_window"); ok && value > 0 {
			model.ContextWindow = value
		}
		// opencode 系の応答は文脈長を limit.context で返す。
		if model.ContextLength == 0 && model.ContextWindow == 0 {
			if limit, ok := objectField(record, "limit"); ok {
				if value, ok := intField(limit, "context"); ok && value > 0 {
					model.ContextLength = value
				}
			}
		}
		// Gemini ネイティブ API の応答は入力トークン上限を inputTokenLimit で返す。
		if model.ContextLength == 0 && model.ContextWindow == 0 {
			if value, ok := intField(record, "inputTokenLimit"); ok && value > 0 {
				model.ContextLength = value
			}
		}
		if pricing, ok := objectField(record, "pricing"); ok {
			model.Pricing = normalizePricing(pricing)
		}
		model.Protocol = modelProtocol(record)
		model.ReasoningSupported, model.ReasoningEfforts = modelReasoning(record)
		model.VisionSupported = modelVision(record)
		models = append(models, model)
	}
	return models, nil
}

// modelVision はモデルの画像入力（vision）対応を返す。
//
// 対応が判明しているときだけ *bool を返す（true なら対応、false なら非対応）。
// 応答に情報が無ければ nil（不明）。次の形式を受け付ける。
//   - OpenRouter 形式: architecture.input_modalities の並びに "image" を含むか
//   - opencode-go 形式: capabilities.vision.supported（真偽値）
//   - 汎用形式: supported_modalities / input_modalities の並びに "image" を含むか
//
// 入力モダリティが分かるフィールドだけで判定する。単体の modalities はプロバイダ
// によっては出力（output）を意味する場合もあり、入力と誤読すると対応モデルを非対応
// と誤判定するため採用しない。
//
// input_modalities に "image" が含まれないことは非対応と読むが、フィールド自体が
// 無い応答（多くのプロバイダ）は不明として扱い、ビジョンゲートを回避しない
// （推論対応の modelReasoning と同じ考え方）。
func modelVision(record map[string]any) *bool {
	// OpenRouter 形式。
	if arch, ok := objectField(record, "architecture"); ok {
		if modalities := stringList(arch["input_modalities"]); len(modalities) > 0 {
			supported := containsEqualFold(modalities, "image")
			return &supported
		}
	}
	// opencode-go 形式。
	if capabilities, ok := objectField(record, "capabilities"); ok {
		if vision, ok := objectField(capabilities, "vision"); ok {
			switch value := vision["supported"].(type) {
			case bool:
				return &value
			}
		}
	}
	// 汎用形式。入力モダリティが分かるキーだけを見る。
	for _, key := range []string{"supported_modalities", "input_modalities"} {
		if modalities := stringList(record[key]); len(modalities) > 0 {
			supported := containsEqualFold(modalities, "image")
			return &supported
		}
	}
	return nil
}

// containsEqualFold は並びに大文字小文字を無視した等価な要素が含まれるかを返す。
func containsEqualFold(list []string, target string) bool {
	for _, value := range list {
		if strings.EqualFold(strings.TrimSpace(value), target) {
			return true
		}
	}
	return false
}

// modelReasoning はモデルの推論対応を返す。
//
// opencode-go は capabilities.reasoning（supported / effort 一覧）、
// OpenRouter は reasoning.supported_efforts を返す。どちらも無ければ不明（nil）を返す。
func modelReasoning(record map[string]any) (*bool, []string) {
	// OpenRouter 形式。
	if reasoning, ok := objectField(record, "reasoning"); ok {
		if efforts := stringList(reasoning["supported_efforts"]); len(efforts) > 0 {
			supported := true
			return &supported, normalizeEfforts(efforts)
		}
		if _, defined := reasoning["supported_efforts"]; defined {
			// 一覧はあるが空（一覧が無い形式と区別しない）。
			return nil, nil
		}
		if _, defined := reasoning["default_effort"]; defined {
			// 対応レベル一覧が無いので不明として扱う。
			return nil, nil
		}
		// reasoning オブジェクトはあるが、対応レベルが判明しない。
		_ = reasoning
	}
	// opencode-go 形式。
	if capabilities, ok := objectField(record, "capabilities"); ok {
		if reasoning, ok := objectField(capabilities, "reasoning"); ok {
			switch value := reasoning["supported"].(type) {
			case bool:
				if !value {
					supported := false
					return &supported, nil
				}
				supported := true
				return &supported, normalizeEfforts(stringList(reasoning["effort"]))
			}
			if efforts := stringList(reasoning["effort"]); len(efforts) > 0 {
				supported := true
				return &supported, normalizeEfforts(efforts)
			}
		}
	}
	return nil, nil
}

// normalizeEfforts は Thinking Level の一覧を正規化する（小文字化・空白除去・重複除去・空除去）。
func normalizeEfforts(efforts []string) []string {
	seen := make(map[string]bool, len(efforts))
	result := make([]string, 0, len(efforts))
	for _, effort := range efforts {
		effort = strings.ToLower(strings.TrimSpace(effort))
		if effort == "" || seen[effort] {
			continue
		}
		seen[effort] = true
		result = append(result, effort)
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

// stringList は any の文字列配列を []string へ変換する（文字列以外は除く）。
func stringList(value any) []string {
	list, ok := value.([]any)
	if !ok {
		return nil
	}
	result := make([]string, 0, len(list))
	for _, effort := range list {
		if effort == nil {
			continue
		}
		if text, ok := effort.(string); ok {
			if text != "" {
				result = append(result, text)
			}
		}
	}
	return result
}

// modelProtocol は models_url 応答の 1 件から Freeman 内部のプロトコル名を決める。
//
// opencode-go は recommended_api と api（キー → {base_url,...}）を返す。
// 規則（計画書 §4.2）: recommended_api が api にある（api が無ければ無条件）→
// api が単一キー → api に chat-completions → api に responses →
// api のソート順で最初のキー。どちらも無ければ空（プロファイル既定へのフォールバック）。
func modelProtocol(record map[string]any) string {
	recommended := stringField(record, "recommended_api")
	apiObj, hasAPI := objectField(record, "api")
	if recommended != "" {
		if !hasAPI {
			return upstreamProtocolName(recommended)
		}
		if _, ok := apiObj[recommended]; ok {
			return upstreamProtocolName(recommended)
		}
	}
	if !hasAPI || len(apiObj) == 0 {
		return ""
	}
	if len(apiObj) == 1 {
		for key := range apiObj {
			return upstreamProtocolName(key)
		}
	}
	if _, ok := apiObj["chat-completions"]; ok {
		return upstreamProtocolName("chat-completions")
	}
	if _, ok := apiObj["responses"]; ok {
		return upstreamProtocolName("responses")
	}
	return upstreamProtocolName(firstMapKey(apiObj))
}

// upstreamProtocolName は上流の API 種別名を Freeman 内部名へ変換する。
// 対応外の名前はそのまま保持する（空に潰すとフォールバックと区別できないため）。
func upstreamProtocolName(raw string) string {
	switch strings.TrimSpace(raw) {
	case "chat-completions":
		return protocolOpenAIChat
	case "responses":
		return protocolOpenAIResponses
	default:
		return strings.TrimSpace(raw)
	}
}

// firstMapKey はマップキーのソート順で最初のものを返す。
func firstMapKey(object map[string]any) string {
	first := ""
	for key := range object {
		if first == "" || key < first {
			first = key
		}
	}
	return first
}

// modelEntries は応答からモデルの配列を取り出す。
func modelEntries(body []byte) ([]any, error) {
	decoded, err := decodeAny(body)
	if err != nil {
		return nil, newError("models_url の応答が JSON ではありません", err)
	}
	switch typed := decoded.(type) {
	case []any:
		return typed, nil
	case map[string]any:
		for _, key := range []string{"data", "models"} {
			if entries, ok := typed[key].([]any); ok {
				return entries, nil
			}
		}
	}
	return nil, newError("models_url の応答にモデル一覧がありません", nil)
}

// normalizePricing は単価を 100 万トークンあたりへ揃える。数値が無ければ nil。
func normalizePricing(raw map[string]any) *Pricing {
	pricing := Pricing{}
	found := false
	if value, ok := firstNumberField(raw, "prompt", "input"); ok && value >= 0 {
		pricing.Input, found = value*tokensPerMillion, true
	}
	if value, ok := firstNumberField(raw, "completion", "output"); ok && value >= 0 {
		pricing.Output, found = value*tokensPerMillion, true
	}
	if value, ok := firstNumberField(raw, "input_cache_read", "cached_input"); ok && value >= 0 {
		pricing.CachedInput, found = value*tokensPerMillion, true
	}
	if value, ok := firstNumberField(raw, "input_cache_write", "cache_write"); ok && value >= 0 {
		pricing.CacheWrite, found = value*tokensPerMillion, true
	}
	if !found {
		return nil
	}
	return &pricing
}

// decodeAny は JSON を数値精度を保ってデコードする。
func decodeAny(body []byte) (any, error) {
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return nil, err
	}
	return decoded, nil
}

// stringField はオブジェクトの文字列項目を返す。
func stringField(object map[string]any, key string) string {
	value, _ := object[key].(string)
	return strings.TrimSpace(value)
}
