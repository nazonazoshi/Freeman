package config

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"freeman/internal/i18n"
	"freeman/internal/secret"
)

// config テーブルのキー。
//
// 画面から変更する利用者設定だけを SQLite へ置く。config.json には起動前に
// 必要な定義（db.path / server / log / プロバイダ接続定義 / MCPサーバ定義など）を残す。
const (
	// KeyDefaultProvider は既定プロバイダ名。
	KeyDefaultProvider = "default_provider"
	// KeyLocale は UI の表示言語（"ja" / "en"）。
	KeyLocale = "ui.locale"
	// KeySystemPromptAppend はシステムプロンプト追記本文。
	KeySystemPromptAppend = "system_prompt_append"
	// KeySubagentPresets はサブエージェントプリセット一覧の JSON。
	KeySubagentPresets = "subagent.presets"
	// KeyAgentMaxDurationMin は親エージェントの実行時間上限（分、0 は無制限）。
	KeyAgentMaxDurationMin = "agent.max_duration_m"
	// KeySubagentMaxDurationMin はサブエージェントの実行時間上限（分、0 は無制限）。
	KeySubagentMaxDurationMin = "subagent.max_duration_m"
	// KeyMCPServerEnabledPrefix は MCPサーバ個別の有効／無効。0 / 1 で保存する。
	KeyMCPServerEnabledPrefix = "mcp.server.enabled."
	// KeyAPIKeyPrefix はプロバイダのAPIキー暗号文（enc:v1:）。平文は入れない。
	KeyAPIKeyPrefix = "provider.api_key."
	// KeyAPIToken は非同期 HTTP API トークンの暗号文（enc:v1:）。平文は入れない。
	KeyAPIToken = "server.api_token"
)

// AppConfigStore は config テーブルへの読み書きの抽象。
type AppConfigStore interface {
	Get(ctx context.Context, key string) (string, bool, error)
	Set(ctx context.Context, key, value string, updatedAt time.Time) error
	Delete(ctx context.Context, key string) error
}

// nowFunc は保存時刻を決める。テストで差し替えられるよう変数にしている。
var nowFunc = time.Now

// ApplyAppConfig は cfg の利用者設定を config テーブルの値で上書きする。
//
// 項目ごとにキーが無ければ config.json の値をそのまま使う（移行前互換）。
// 外部DB向けに api_key は暗号文を復号してから入れる。検証は呼び出し側で normalize を行う。
func (c *Config) ApplyAppConfig(ctx context.Context, store AppConfigStore) error {
	if store == nil {
		return nil
	}
	if value, ok, err := store.Get(ctx, KeyDefaultProvider); err != nil {
		return fmt.Errorf("既定プロバイダの設定の読み込みに失敗しました: %w", err)
	} else if ok {
		c.DefaultProvider = value
	}
	if value, ok, err := store.Get(ctx, KeyLocale); err != nil {
		return fmt.Errorf("表示言語の設定の読み込みに失敗しました: %w", err)
	} else if ok {
		if !i18n.Valid(value) {
			return fmt.Errorf("ui.locale が不正です: %q", value)
		}
		c.UI.Locale = value
	}
	if value, ok, err := store.Get(ctx, KeySystemPromptAppend); err != nil {
		return fmt.Errorf("システムプロンプト追記の読み込みに失敗しました: %w", err)
	} else if ok {
		c.Agent.SystemPromptAppend = value
	}
	if value, ok, err := store.Get(ctx, KeyAgentMaxDurationMin); err != nil {
		return fmt.Errorf("親エージェントの実行時間上限の読み込みに失敗しました: %w", err)
	} else if ok {
		minutes, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || minutes < 0 || minutes > MaxDurationMinLimit {
			return fmt.Errorf("親エージェントの実行時間上限が不正です: %q", value)
		}
		c.Agent.MaxDurationMin = minutes
	}
	if value, ok, err := store.Get(ctx, KeySubagentMaxDurationMin); err != nil {
		return fmt.Errorf("サブエージェントの実行時間上限の読み込みに失敗しました: %w", err)
	} else if ok {
		minutes, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || minutes < 0 || minutes > MaxDurationMinLimit {
			return fmt.Errorf("サブエージェントの実行時間上限が不正です: %q", value)
		}
		c.Subagent.MaxDurationMin = minutes
	}
	if value, ok, err := store.Get(ctx, KeySubagentPresets); err != nil {
		return fmt.Errorf("サブエージェントプリセットの読み込みに失敗しました: %w", err)
	} else if ok {
		var presets []SubagentPreset
		if err := json.Unmarshal([]byte(value), &presets); err != nil {
			return fmt.Errorf("サブエージェントプリセットの解析に失敗しました: %w", err)
		}
		c.Subagent.Presets = presets
	}
	// API トークンは暗号文として保存されている。空文字の行は無効化を表す。
	if value, ok, err := store.Get(ctx, KeyAPIToken); err != nil {
		return fmt.Errorf("API トークンの読み込みに失敗しました: %w", err)
	} else if ok {
		if value == "" {
			c.Server.APIToken = ""
		} else {
			plain, err := c.decryptAPITokenValue(value)
			if err != nil {
				return fmt.Errorf("server.api_token: %w", err)
			}
			c.Server.APIToken = plain
		}
	}
	// API キーは暗号文として保存されている。存在するプロバイダだけ復号して上書きする。
	for name, provider := range c.Providers {
		value, ok, err := store.Get(ctx, KeyAPIKeyPrefix+name)
		if err != nil {
			return fmt.Errorf("プロバイダ %s の API キーの読み込みに失敗しました: %w", name, err)
		}
		if !ok {
			continue
		}
		if value == "" {
			provider.APIKey = ""
			c.Providers[name] = provider
			continue
		}
		plain, err := decryptSecretValue(c.Home, value)
		if err != nil {
			return fmt.Errorf("providers.%s.api_key: %w", name, err)
		}
		provider.APIKey = plain
		c.Providers[name] = provider
	}
	// MCPサーバの有効／無効は名前ごと。config.json に無いサーバのキーは無視する。
	if c.MCP.Servers != nil {
		for name, server := range c.MCP.Servers {
			value, ok, err := store.Get(ctx, KeyMCPServerEnabledPrefix+name)
			if err != nil {
				return fmt.Errorf("MCP サーバ %s の有効設定の読み込みに失敗しました: %w", name, err)
			}
			if !ok {
				continue
			}
			switch value {
			case "1":
				enabled := true
				server.Enabled = &enabled
			case "0":
				enabled := false
				server.Enabled = &enabled
			default:
				return fmt.Errorf("MCP サーバ %s の有効設定が不正です: %q", name, value)
			}
			c.MCP.Servers[name] = server
		}
	}
	return nil
}

// decryptSecretValue は enc:v1: 形式なら復号し、平文はそのまま返す。
func decryptSecretValue(home, value string) (string, error) {
	if !secret.IsEncrypted(value) {
		return value, nil
	}
	cipher, err := secret.Load(home)
	if err != nil {
		return "", err
	}
	return cipher.Decrypt(value)
}

// decryptAPITokenValue は api_token 用途の AAD で復号する。
func (c *Config) decryptAPITokenValue(value string) (string, error) {
	if !secret.IsEncrypted(value) {
		return value, nil
	}
	cipher, err := secret.Load(c.Home)
	if err != nil {
		return "", err
	}
	return cipher.DecryptWithAAD(value, secret.AADAPIToken)
}

// encryptAPITokenValue は api_token 用途の AAD で暗号化する。
func encryptAPITokenValue(home, plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	if secret.IsEncrypted(plain) {
		return plain, nil
	}
	cipher, err := secret.LoadOrCreate(home)
	if err != nil {
		return "", err
	}
	return cipher.EncryptWithAAD(plain, secret.AADAPIToken)
}

// encryptSecretValue は平文を enc:v1: へ暗号化する。空文字は空のままでよい（呼び出し側で削除する）。
func encryptSecretValue(home, plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	if secret.IsEncrypted(plain) {
		return plain, nil
	}
	cipher, err := secret.LoadOrCreate(home)
	if err != nil {
		return "", err
	}
	return cipher.Encrypt(plain)
}

// SeedAppConfigFromConfig は config.json の利用者設定を config テーブルへ初回移行する。
//
// 既にキーが存在する場合は上書きしない。空のAPIキーは移行しない（未設定のままにする）。
// 戻り値は移行したキーの数。
func (c *Config) SeedAppConfigFromConfig(ctx context.Context, store AppConfigStore) (int, error) {
	if store == nil {
		return 0, nil
	}
	now := nowFunc().UTC()
	migrated := 0
	setIfAbsent := func(key, value string) error {
		_, ok, err := store.Get(ctx, key)
		if err != nil {
			return fmt.Errorf("設定 %s の確認に失敗しました: %w", key, err)
		}
		if ok {
			return nil
		}
		if err := store.Set(ctx, key, value, now); err != nil {
			return fmt.Errorf("設定 %s の保存に失敗しました: %w", key, err)
		}
		migrated++
		return nil
	}

	if err := setIfAbsent(KeyDefaultProvider, c.DefaultProvider); err != nil {
		return migrated, err
	}
	if strings.TrimSpace(c.Agent.SystemPromptAppend) != "" {
		if err := setIfAbsent(KeySystemPromptAppend, c.Agent.SystemPromptAppend); err != nil {
			return migrated, err
		}
	}
	if err := setIfAbsent(KeyAgentMaxDurationMin, strconv.Itoa(c.Agent.MaxDurationMin)); err != nil {
		return migrated, err
	}
	if err := setIfAbsent(KeySubagentMaxDurationMin, strconv.Itoa(c.Subagent.MaxDurationMin)); err != nil {
		return migrated, err
	}
	if len(c.Subagent.Presets) > 0 {
		data, err := json.Marshal(c.Subagent.Presets)
		if err != nil {
			return migrated, fmt.Errorf("サブエージェントプリセットの変換に失敗しました: %w", err)
		}
		if err := setIfAbsent(KeySubagentPresets, string(data)); err != nil {
			return migrated, err
		}
	}
	for name, provider := range c.Providers {
		if strings.TrimSpace(provider.APIKey) == "" {
			continue
		}
		key := KeyAPIKeyPrefix + name
		// 既に DB 側にある場合は暗号化も鍵の生成もしない（既存暗号文と鍵の組み合わせを壊さない）。
		if _, ok, err := store.Get(ctx, key); err != nil {
			return migrated, fmt.Errorf("設定 %s の確認に失敗しました: %w", key, err)
		} else if ok {
			continue
		}
		encrypted, err := encryptSecretValue(c.Home, provider.APIKey)
		if err != nil {
			return migrated, fmt.Errorf("providers.%s.api_key の暗号化に失敗しました: %w", name, err)
		}
		if err := store.Set(ctx, key, encrypted, now); err != nil {
			return migrated, fmt.Errorf("設定 %s の保存に失敗しました: %w", key, err)
		}
		migrated++
	}
	for name, server := range c.MCP.Servers {
		value := "1"
		if !server.IsEnabled() {
			value = "0"
		}
		if err := setIfAbsent(KeyMCPServerEnabledPrefix+name, value); err != nil {
			return migrated, err
		}
	}
	if strings.TrimSpace(c.Server.APIToken) != "" {
		if _, ok, err := store.Get(ctx, KeyAPIToken); err != nil {
			return migrated, fmt.Errorf("設定 %s の確認に失敗しました: %w", KeyAPIToken, err)
		} else if !ok {
			encrypted, err := encryptAPITokenValue(c.Home, c.Server.APIToken)
			if err != nil {
				return migrated, fmt.Errorf("server.api_token の暗号化に失敗しました: %w", err)
			}
			if err := store.Set(ctx, KeyAPIToken, encrypted, nowFunc().UTC()); err != nil {
				return migrated, fmt.Errorf("設定 %s の保存に失敗しました: %w", KeyAPIToken, err)
			}
			migrated++
		}
	}
	return migrated, nil
}

// SetLocale は表示言語を設定へ反映し、config テーブルへ保存する。
func (c *Config) SetLocale(ctx context.Context, store AppConfigStore, locale string) error {
	locale = strings.TrimSpace(locale)
	if !i18n.Valid(locale) {
		return fmt.Errorf("ui.locale は \"ja\" または \"en\" で指定してください: %q", locale)
	}
	if store != nil {
		if err := store.Set(ctx, KeyLocale, locale, nowFunc().UTC()); err != nil {
			return err
		}
	}
	c.UI.Locale = locale
	return nil
}

// SetDefaultProvider は既定プロバイダを設定へ反映し、config テーブルへ保存する。
func (c *Config) SetDefaultProvider(ctx context.Context, store AppConfigStore, name string) error {
	if store != nil {
		if err := store.Set(ctx, KeyDefaultProvider, name, nowFunc().UTC()); err != nil {
			return err
		}
	}
	c.DefaultProvider = name
	return nil
}

// SetSystemPromptAppend はシステムプロンプト追記を設定へ反映し、config テーブルへ保存する。
func (c *Config) SetSystemPromptAppend(ctx context.Context, store AppConfigStore, text string) error {
	if store != nil {
		if err := store.Set(ctx, KeySystemPromptAppend, text, nowFunc().UTC()); err != nil {
			return err
		}
	}
	c.Agent.SystemPromptAppend = text
	return nil
}

// SetAgentMaxDurationMin は親エージェントの実行時間上限（分）を設定へ反映し、config テーブルへ保存する。
func (c *Config) SetAgentMaxDurationMin(ctx context.Context, store AppConfigStore, minutes int) error {
	if minutes < 0 || minutes > MaxDurationMinLimit {
		return fmt.Errorf("agent.max_duration_m は 0〜%d で指定してください: %d", MaxDurationMinLimit, minutes)
	}
	if store != nil {
		if err := store.Set(ctx, KeyAgentMaxDurationMin, strconv.Itoa(minutes), nowFunc().UTC()); err != nil {
			return err
		}
	}
	c.Agent.MaxDurationMin = minutes
	return nil
}

// SetSubagentMaxDurationMin はサブエージェントの実行時間上限（分）を設定へ反映し、config テーブルへ保存する。
func (c *Config) SetSubagentMaxDurationMin(ctx context.Context, store AppConfigStore, minutes int) error {
	if minutes < 0 || minutes > MaxDurationMinLimit {
		return fmt.Errorf("subagent.max_duration_m は 0〜%d で指定してください: %d", MaxDurationMinLimit, minutes)
	}
	if store != nil {
		if err := store.Set(ctx, KeySubagentMaxDurationMin, strconv.Itoa(minutes), nowFunc().UTC()); err != nil {
			return err
		}
	}
	c.Subagent.MaxDurationMin = minutes
	return nil
}

// SetSubagentPresets はプリセット一覧を設定へ反映し、config テーブルへ JSON で保存する。
func (c *Config) SetSubagentPresets(ctx context.Context, store AppConfigStore, presets []SubagentPreset) error {
	if store != nil {
		data, err := json.Marshal(presets)
		if err != nil {
			return fmt.Errorf("サブエージェントプリセットの変換に失敗しました: %w", err)
		}
		if err := store.Set(ctx, KeySubagentPresets, string(data), nowFunc().UTC()); err != nil {
			return err
		}
	}
	c.Subagent.Presets = presets
	return nil
}

// SetMCPServerEnabled は MCPサーバの有効／無効を設定へ反映し、config テーブルへ保存する。
func (c *Config) SetMCPServerEnabled(ctx context.Context, store AppConfigStore, name string, enabled bool) error {
	server, ok := c.MCP.Servers[name]
	if !ok {
		return fmt.Errorf("MCP サーバが設定にありません: %s", name)
	}
	if store != nil {
		flag := "0"
		if enabled {
			flag = "1"
		}
		if err := store.Set(ctx, KeyMCPServerEnabledPrefix+name, flag, nowFunc().UTC()); err != nil {
			return err
		}
	}
	value := enabled
	server.Enabled = &value
	c.MCP.Servers[name] = server
	return nil
}

// SetProviderAPIKey はAPIキーを暗号化して config テーブルへ保存し、設定へ平文で反映する。
//
// 空文字はキーを削除する（環境変数フォールバックに委ねる）。
func (c *Config) SetProviderAPIKey(ctx context.Context, store AppConfigStore, name, plain string) error {
	provider, ok := c.Providers[name]
	if !ok {
		return fmt.Errorf("プロバイダが設定にありません: %s", name)
	}
	if strings.TrimSpace(plain) == "" {
		// 明示的に空文字を保存して「削除済み」を表す。行を消すと初回シードが
		// config.json の旧キーを再投入してしまうため、空文字の行で上書きする。
		if store != nil {
			if err := store.Set(ctx, KeyAPIKeyPrefix+name, "", nowFunc().UTC()); err != nil {
				return err
			}
		}
		provider.APIKey = ""
		c.Providers[name] = provider
		return nil
	}
	encrypted, err := encryptSecretValue(c.Home, plain)
	if err != nil {
		return fmt.Errorf("providers.%s.api_key の暗号化に失敗しました: %w", name, err)
	}
	if store != nil {
		if err := store.Set(ctx, KeyAPIKeyPrefix+name, encrypted, nowFunc().UTC()); err != nil {
			return err
		}
	}
	provider.APIKey = plain
	c.Providers[name] = provider
	return nil
}

// SetAPIToken は API トークンを用途別 AAD で暗号化して config テーブルへ保存し、設定へ平文で反映する。
//
// 空文字はトークンを無効化する（行を消すと初回シードが旧値を再投入するため空文字の行で上書きする）。
func (c *Config) SetAPIToken(ctx context.Context, store AppConfigStore, plain string) error {
	plain = strings.TrimSpace(plain)
	if plain == "" {
		if store != nil {
			if err := store.Set(ctx, KeyAPIToken, "", nowFunc().UTC()); err != nil {
				return err
			}
		}
		c.Server.APIToken = ""
		return nil
	}
	if utf8.RuneCountInString(plain) < MinAPITokenLength {
		return fmt.Errorf("server.api_token は %d 文字以上で指定してください", MinAPITokenLength)
	}
	encrypted, err := encryptAPITokenValue(c.Home, plain)
	if err != nil {
		return fmt.Errorf("server.api_token の暗号化に失敗しました: %w", err)
	}
	if store != nil {
		if err := store.Set(ctx, KeyAPIToken, encrypted, nowFunc().UTC()); err != nil {
			return err
		}
	}
	c.Server.APIToken = plain
	return nil
}
