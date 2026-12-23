package handler

import (
	"context"
	"encoding/json"
	"html/template"
	"slices"
	"strconv"
	"strings"
	"time"

	"freeman/internal/agent"
	"freeman/internal/attachment"
	"freeman/internal/format"
	"freeman/internal/i18n"
	"freeman/internal/provider"
	"freeman/internal/repository"
	"freeman/internal/transcript"
	"freeman/internal/web/chat"
	"freeman/internal/web/markdown"
)

// toolOutputPreviewLines は失敗したツールの出力末尾の表示行数。
const toolOutputPreviewLines = 20

// cwdGroup は左ペインの作業ディレクトリ単位のまとまり。
type cwdGroup struct {
	// ID はタブ・パネルの id に使う連番。パスは id に使えない文字を含む。
	ID string
	// Path はパネルの見出しに出す作業ディレクトリのフルパス。
	Path string
	// HasPath は Path が実際の作業ディレクトリかどうか。
	// 空の cwd をまとめた「(作業ディレクトリなし)」では false になり、
	// このディレクトリで新規セッションを始めるボタンも出さない。
	HasPath bool
	// Label はタブに出す短い名前（パスの末尾）。同名があれば親要素込みに広げて一意にする。
	Label string
	// Rows はこのディレクトリのセッション。更新の新しい順。
	Rows []chat.SessionRow
	// Running はこのディレクトリに実行中の親セッションがあるか。
	// タブに実行中の印を出すために使う（JS 側の判定も親行のみ）。
	Running bool
}

// groupSessionsByCWD は一覧を作業ディレクトリごとにまとめる。
//
// 並びは入力の順（更新の新しい順）で、グループは最初に現れた位置に置く。
// 空の cwd は 1 つのまとまりに寄せる。
func groupSessionsByCWD(rows []chat.SessionRow, locales ...i18n.Locale) []cwdGroup {
	locale := localeOf(locales...)
	groups := make([]cwdGroup, 0, len(rows))
	index := make(map[string]int, len(rows))
	for _, row := range rows {
		path := row.CWD
		hasPath := path != ""
		if !hasPath {
			path = localized(locale, "views.no_cwd", "(作業ディレクトリなし)")
		}
		i, ok := index[path]
		if !ok {
			i = len(groups)
			index[path] = i
			groups = append(groups, cwdGroup{ID: strconv.Itoa(i), Path: path, HasPath: hasPath, Label: cwdTabLabel(path)})
		}
		groups[i].Rows = append(groups[i].Rows, row)
		if row.Running {
			groups[i].Running = true
		}
	}
	uniquifyCWDTabLabels(groups)
	return groups
}

// sortCWDGroupsByLatestSession は cwd グループを最新セッションの更新日時が
// 新しい順に並べる（同時刻は元の順）。グループ内の行も更新の新しい順にする。
//
// ヘッダーのセッションメニュー（既存セッション一覧）はフォルダ名順ではなく、
// 最新のセッションがあるフォルダから順に出すために使う。
func sortCWDGroupsByLatestSession(groups []cwdGroup) {
	for i := range groups {
		slices.SortStableFunc(groups[i].Rows, func(a, b chat.SessionRow) int {
			return b.UpdatedAt.Compare(a.UpdatedAt)
		})
	}
	slices.SortStableFunc(groups, func(a, b cwdGroup) int {
		return latestSessionTime(b).Compare(latestSessionTime(a))
	})
}

// latestSessionTime はグループ内で最も新しいセッションの更新日時を返す。
func latestSessionTime(group cwdGroup) time.Time {
	if len(group.Rows) == 0 {
		return time.Time{}
	}
	return group.Rows[0].UpdatedAt
}

// cwdTabLabel はタブに出す短い名前。末尾の要素を取り、"/" のときなどはパス自体を返す。
// 区切りは Unix の "/" と Windows の "\" の両方を受け付ける。
func cwdTabLabel(path string) string {
	trimmed := strings.TrimRight(path, `/\`)
	if trimmed == "" {
		return path
	}
	if index := strings.LastIndexAny(trimmed, `/\`); index >= 0 {
		return trimmed[index+1:]
	}
	return trimmed
}

// uniquifyCWDTabLabels は同名ラベルを全て親要素込みに広げ、一意にする。
// 例: /a/proj と /b/proj は両方とも a/proj, b/proj になる。さらに重なる場合はフルパスまで広げる。
func uniquifyCWDTabLabels(groups []cwdGroup) {
	for {
		counts := make(map[string]int, len(groups))
		for _, g := range groups {
			counts[g.Label]++
		}
		duplicated := false
		for i := range groups {
			if counts[groups[i].Label] <= 1 {
				continue
			}
			duplicated = true
			groups[i].Label = widenCWDTabLabel(groups[i].Path, groups[i].Label)
		}
		if !duplicated {
			return
		}
	}
}

// widenCWDTabLabel は label の前にパスの親要素を1つ追加する。もう広げられない場合はパス自体を返す。
// 区切りは Unix の "/" と Windows の "\" の両方を受け付ける。
func widenCWDTabLabel(path string, label string) string {
	parts := strings.FieldsFunc(path, isPathSeparator)
	labelParts := strings.FieldsFunc(label, isPathSeparator)
	if len(labelParts) >= len(parts) || len(parts) == 0 {
		return path
	}
	return strings.Join(parts[len(parts)-len(labelParts)-1:], "/")
}

// isPathSeparator は Unix と Windows のパス区切りを表す。
func isPathSeparator(r rune) bool {
	return r == '/' || r == '\\'
}

// sessionPage は GET /sessions/:id の描画内容。
type sessionPage struct {
	Session      chat.SessionRow
	Conversation conversationView
	MaxRunes     int
	// RenameTitle はタイトル変更の入力欄に入れる現在値。未設定なら空文字。
	// 表示用の Session.Title は「(無題)」を含むため、そのまま入力欄へは使わない。
	RenameTitle string
	// AttachmentMaxBytes は 1 ファイルの添付上限（UI の事前検証用）。
	AttachmentMaxBytes int64
	// Settings はセッション設定用のモデル選択肢と Thinking Level。
	Settings *sessionSettingsDTO
	// InitialDataJSON は Svelte アイランドへ埋め込む初期データ JSON（S1-3）。
	// 空の場合は埋め込まない（断片描画時など）。
	// template.JS 型にすることで html/template に文字列として二重エンコードさせない。
	InitialDataJSON template.JS
}

// sessionSettingsDTO は Svelte アイランドが埋め込む設定用 DTO（S1-3）。
type sessionSettingsDTO struct {
	CurrentModelIndex int              `json:"current_model_index"`
	ReasoningEffort   string           `json:"reasoning_effort"`
	ReasoningLevels   []string         `json:"reasoning_levels"`
	ModelOptions      []modelOptionDTO `json:"model_options"`
}

// modelOptionDTO は選択肢1件（設定保存の添字とモデル別レベル）。
type modelOptionDTO struct {
	Index           int      `json:"index"`
	Provider        string   `json:"provider"`
	ModelID         string   `json:"model_id"`
	ReasoningLevels []string `json:"reasoning_levels"`
	// VisionSupported は画像入力（vision）対応。nil は不明（表示に使わない）。
	VisionSupported *bool `json:"vision_supported,omitempty"`
}

// chatInitialData は <script type="application/json" id="initial-data"> へ埋め込む初期データ。
// Conversation は案A（実行中部分保存行を除く）で構築済みの DTO をそのまま載せる。
type chatInitialData struct {
	Conversation       ConversationDTO     `json:"conversation"`
	Settings           *sessionSettingsDTO `json:"settings"`
	Session            chatInitialSession  `json:"session"`
	MaxRunes           int                 `json:"max_runes"`
	AttachmentMaxBytes int64               `json:"attachment_max_bytes"`
	BasePath           string              `json:"base_path"`
	CSRFToken          string              `json:"csrf_token"`
}

// chatInitialSession は画面上部と Svelte アイランドが共有するセッション表示情報。
type chatInitialSession struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	CWD         string `json:"cwd"`
	GitBranch   string `json:"git_branch,omitempty"`
	Provider    string `json:"provider"`
	Model       string `json:"model"`
	Subagent    bool   `json:"subagent"`
	ParentID    string `json:"parent_id"`
	Preset      string `json:"preset"`
	Label       string `json:"label"`
	RenameTitle string `json:"rename_title"`
}

// buildChatInitialData は sessionPage から埋め込み用初期データを組み立てる。
// 会話 DTO は呼び出し側で案A除外済みのものを渡す（toDTO(build(excludeRunningPartial(...)))）。
func buildChatInitialData(ctx context.Context, page sessionPage, dto ConversationDTO, basePath, csrfToken string) chatInitialData {
	data := chatInitialData{
		Conversation: dto,
		Session: chatInitialSession{
			ID:          page.Session.ID,
			Title:       page.Session.Title,
			CWD:         page.Session.CWD,
			GitBranch:   gitBranch(ctx, page.Session.CWD),
			Provider:    page.Session.Provider,
			Model:       page.Session.Model,
			Subagent:    page.Session.Subagent(),
			ParentID:    page.Session.ParentID,
			Preset:      page.Session.Preset,
			Label:       page.Session.Label,
			RenameTitle: page.RenameTitle,
		},
		MaxRunes:           page.MaxRunes,
		AttachmentMaxBytes: page.AttachmentMaxBytes,
		BasePath:           basePath,
		CSRFToken:          csrfToken,
	}
	if !page.Session.Subagent() {
		data.Settings = page.Settings
	}
	return data
}

// toSessionSettingsDTO はアクション・設定画面で使うモデル選択肢の DTO を組み立てる。
func toSessionSettingsDTO(
	options []chat.SessionModelOption, currentProvider, currentModel, effort string,
) *sessionSettingsDTO {
	currentIndex, model := currentModelOption(options, currentProvider, currentModel)
	modelOptions := make([]modelOptionDTO, 0, len(options))
	for _, opt := range options {
		item := opt.Model
		modelOptions = append(modelOptions, modelOptionDTO{
			Index:           opt.Index,
			Provider:        opt.Provider,
			ModelID:         item.ID,
			ReasoningLevels: chat.ReasoningLevelsFor(&item),
			VisionSupported: item.VisionSupported,
		})
	}
	levels := append([]string{}, chat.ReasoningLevelsFor(model)...)
	if effort != "" && !slices.Contains(levels, effort) {
		levels = append(levels, effort)
	}
	return &sessionSettingsDTO{
		CurrentModelIndex: currentIndex,
		ReasoningEffort:   effort,
		ReasoningLevels:   levels,
		ModelOptions:      modelOptions,
	}
}

// currentModelOption は選択中のプロバイダ・モデルとその添字を返す。
func currentModelOption(options []chat.SessionModelOption, providerName, current string) (int, *provider.Model) {
	for _, option := range options {
		if option.Provider == providerName && option.Model.ID == current {
			model := option.Model
			return option.Index, &model
		}
	}
	return 0, nil
}

// marshalInitialDataJSON は埋め込み用 JSON 文字列を返す（chatInitialData 専用ラッパー）。
// 実際の埋め込みは embedInitialData（initial_data.go）が担い、
// HTML エスケープは無効化しない。返した文字列を template.JS として埋め込む前提で呼ぶ側が扱う。
func marshalInitialDataJSON(data chatInitialData) (string, error) {
	js, err := embedInitialData(data)
	if err != nil {
		return "", err
	}
	return string(js), nil
}

// conversationView は会話欄の描画内容。
type conversationView struct {
	SessionID     string
	Messages      []messageView
	Footer        footerView
	ActiveTurnID  string
	ActiveTurnSeq int
	// TurnError は最新ターンが異常終了・中断したときの理由。正常完了・実行中なら空。
	TurnError string
	// Followups は終了後に実行する追記キュー（R-AGT-10）。
	Followups []followupView
}

// followupView は追記キュー 1 件の表示内容。
type followupView struct {
	// Text は本文。添付だけなら「（添付のみ）」。
	Text string
	// ID は chat.Followup.ID。JSON DTO へそのまま載せる。
	ID string
	// AttachmentIDs はアップロード済みの添付 ID 一覧。JSON DTO で使う。
	AttachmentIDs []string
	// Attachments は表示用の解決済み添付。JSON DTO で使う。
	Attachments []attachmentView
}

// messageKindHandoffSummary は前セッションからの引き継ぎ要約カードを表す表示種別。
const messageKindHandoffSummary = "handoff_summary"

// messageView は 1 メッセージの描画内容。
type messageView struct {
	// Seq は transcript 上の位置（repository.Message.Seq）。JSON DTO のキーに使う（§4.2）。
	Seq int
	// TurnID はこのメッセージを生んだターン ID。nil なら空文字。
	TurnID string
	// Role は user / assistant / tool。
	Role string
	// Kind は表示種別。空なら通常メッセージ、handoff_summary なら引き継ぎ要約カード。
	Kind string
	// HTML は Markdown をサニタイズした本文。
	HTML template.HTML
	// RawText はコピー用に DTO へ載せる生本文（assistant は Markdown 原文）。
	// 表示には使わない。Markdown 変換はサーバーのまま（フロント変換はしない）。
	RawText string
	// Empty は本文が空（ツール呼び出しだけの応答など）を表す。
	Empty bool
	// Tools は assistant のツール呼び出しと、対応する結果。
	Tools []toolRunView
	// ToolGroups は Tools をまとめた表示単位。1 件なら個別行として描画する。
	ToolGroups []toolGroupView
	// Attachments はメッセージに添付された画像・テキスト。
	Attachments []attachmentView
}

// attachmentView は会話本文へ表示する添付 1 件。
type attachmentView struct {
	// ID は添付 ID。原本は GET /attachments/<id> で取得する。
	ID string
	// Kind は image / text。
	Kind string
	// Filename は表示用のファイル名。
	Filename string
	// Width と Height は画像の寸法。画像以外は 0。
	Width  int
	Height int
}

// toolRunView はツール実行 1 件の 1 行要約と展開表示（A14）。
type toolRunView struct {
	// ToolCallID はモデルの呼び出し ID。開始と完了・再入時の対応付けに使う（§4.2）。
	ToolCallID string
	// Name はツール名。
	Name string
	// Summary は引数の 1 行要約。
	Summary string
	// Kind は表示用の種別（検索 / 読取 / 実行 / 編集 / 書込）。
	Kind string
	// State は running / completed / failed。
	State string
	// ExitCode は終了コード。
	ExitCode int
	// DurationMS は実行時間。
	DurationMS *int64
	// DurationLabel は実行時間の表示（例: 4.8s）。不明なら空。
	DurationLabel string
	// StartedAt は実行開始時刻。
	StartedAt *time.Time
	// EndedAt は実行終了時刻。
	EndedAt *time.Time
	// StartedLabel は開始時刻（HH:MM）。不明なら空。
	StartedLabel string
	// EndedLabel は終了時刻（HH:MM）。不明なら空。
	EndedLabel string
	// Failed は失敗かを表す。
	Failed bool
	// Truncated は出力を切り詰めたかを表す。
	Truncated bool
	// Output はエスケープ済みの出力本文（Markdown 変換はしない）。
	Output template.HTML
	// Preview は失敗時に併記する出力末尾。
	Preview string
	// Attachments はツール結果に添付された画像。
	Attachments []attachmentView
}

// toolGroupView は連続するツール実行を 1 行にまとめた表示内容（案3）。
type toolGroupView struct {
	// ID はグループの安定識別子。先頭 run の ToolCallID（§4.2 / 計画書 §10-2）。
	ID string
	// Runs はまとめたツール実行。2 件以上のときだけ見出しを付ける。
	Runs []toolRunView
	// Label は種別の内訳（例: 検索3・読取2・実行1）。
	Label string
	// State は running / completed / failed / partial_failed。一部だけ失敗したときは partial_failed。
	State string
	// Failed は 1 件でも失敗したかを表す。
	Failed bool
	// FailedCount は失敗したメンバーの件数。全件失敗と部分失敗を区別する。
	FailedCount int
	// DurationLabel はメンバーの実行時間の合計（例: 4.8s）。不明なら空。
	DurationLabel string
	// StartedLabel は先頭メンバーの開始時刻（HH:MM）。不明なら空。
	StartedLabel string
	// EndedLabel は末尾メンバーの終了時刻（HH:MM）。不明なら空。
	EndedLabel string
}

// footerView はフッターの描画内容（モデル・コンテキスト・キャッシュ・コスト）。
type footerView struct {
	// Provider はセッションのプロファイル名。右パネルに表示する。
	Provider     string
	Model        string
	ContextLabel string
	// ContextPercentLabel は文脈長に対する使用率（例: 21%）。文脈長が不明なら空。
	ContextPercentLabel string
	CachedLabel         string
	// CachedHitLabel は直前呼び出しの入力に対するキャッシュ読取率（例: 99%）。
	// LastPromptTokens が不明なら空。
	CachedHitLabel string
	CostLabel      string
	TurnCount      int
}

// buildConversation は DB のメッセージとターンから会話欄を組み立てる（R-SES-10）。
//
// [turn N] / [harness] の user メッセージは表示しない（§4.13.4）。
// ただし前セッションからの引き継ぎ要約ノートだけは専用カードとして表示する。
// Markdown 化するのは AI（assistant）の本文と引き継ぎ要約だけ。
// 通常の user はエスケープした生テキスト、ツール出力も Markdown にしない（applyToolResult 参照）。
// `md.Render` はサニタイズ済みの HTML を返す（A31）。
func buildConversation(
	sessionID string, messages []repository.Message, turns []repository.Turn,
	attachments []repository.Attachment, activeTurnID string, contextWindow int, md *markdown.Renderer,
	locales ...i18n.Locale,
) conversationView {
	locale := localeOf(locales...)
	attachmentsByID := make(map[string]repository.Attachment, len(attachments))
	for _, record := range attachments {
		attachmentsByID[record.ID] = record
	}
	view := conversationView{
		SessionID:    sessionID,
		Messages:     make([]messageView, 0, len(messages)),
		Footer:       buildFooter(turns, messages, contextWindow),
		ActiveTurnID: activeTurnID,
		TurnError:    latestTurnError(turns, locale),
	}
	if activeTurnID != "" {
		for _, turn := range turns {
			if turn.ID == activeTurnID {
				view.ActiveTurnSeq = turn.Seq
				break
			}
		}
	}
	runs := map[string]*toolRunView{}
	for _, message := range messages {
		switch message.Role {
		case transcript.RoleUser:
			if transcript.IsHandoffSummary(transcript.Message{
				Role: transcript.RoleUser, Content: transcript.TextContent(message.Content),
			}) {
				body := strings.TrimSpace(strings.TrimPrefix(message.Content, transcript.HandoffSummaryPrefix))
				if body != "" {
					view.Messages = append(view.Messages, messageView{
						Seq:     message.Seq,
						TurnID:  derefString(message.TurnID),
						Role:    transcript.RoleUser,
						Kind:    messageKindHandoffSummary,
						HTML:    md.Render(body),
						RawText: body,
					})
				}
				continue
			}
			injected := transcript.IsInjected(transcript.Message{
				Role: transcript.RoleUser, Content: transcript.TextContent(message.Content),
			})
			if transcript.IsNote(transcript.Message{
				Role: transcript.RoleUser, Content: transcript.TextContent(message.Content),
			}) && !injected {
				continue
			}
			text, references := userMessageParts(message)
			text = displayUserText(text)
			if injected {
				// [user] はターン境界を避けるための目印で、会話には出さない（R-AGT-9）。
				text = strings.TrimSpace(strings.TrimPrefix(text, transcript.InjectPrefix))
			}
			shown := attachmentViews(references, attachmentsByID)
			if text == "" && len(shown) == 0 {
				continue
			}
			entry := messageView{Seq: message.Seq, TurnID: derefString(message.TurnID), Role: transcript.RoleUser, Attachments: shown}
			if text != "" {
				// ユーザー本文は Markdown にしない（生テキストをエスケープのみ）。
				entry.HTML = template.HTML(template.HTMLEscapeString(text))
			}
			view.Messages = append(view.Messages, entry)
		case transcript.RoleAssistant:
			text, references := userMessageParts(message)
			entry := messageView{
				Seq:         message.Seq,
				TurnID:      derefString(message.TurnID),
				Role:        transcript.RoleAssistant,
				HTML:        md.Render(text),
				RawText:     text,
				Empty:       strings.TrimSpace(text) == "",
				Attachments: attachmentViews(references, attachmentsByID),
			}
			entry.Tools = toolRuns(message.ToolCallsJSON)
			view.Messages = append(view.Messages, entry)
			for index := range view.Messages[len(view.Messages)-1].Tools {
				run := &view.Messages[len(view.Messages)-1].Tools[index]
				if id := toolCallID(message.ToolCallsJSON, index); id != "" {
					runs[id] = run
				}
			}
		case transcript.RoleTool:
			run, ok := runs[derefString(message.ToolCallID)]
			if !ok {
				continue
			}
			_, refs := userMessageParts(message)
			applyToolResult(run, message.Content, message.DurationMS, message.StartedAt, message.EndedAt, attachmentViews(refs, attachmentsByID))
		}
	}
	// グループ化は結果の反映後に行う。結果は Tools の要素を直接書き換えるため。
	groupConversationTools(view.Messages, locale)
	// ツールを直前グループへ移した空 assistant（本文も添付もグループも無い）は落とす。
	// 残すと DTO 復元時に空の <article> になり gap で隙間が空く（ライブ表示には無い現象）。
	view.Messages = slices.DeleteFunc(view.Messages, func(m messageView) bool {
		return m.Role == transcript.RoleAssistant && m.Empty && len(m.ToolGroups) == 0 && len(m.Attachments) == 0 && len(m.Tools) == 0
	})
	return view
}

// groupConversationTools は、テキストを挟まずに連続するツール実行を 1 つの見出しへまとめる（案3）。
//
// ツール結果は role=tool の別メッセージとして保存され、その間に表示しないステータス行が
// 挟まる。そのためメッセージ境界をまたいで、空の assistant（本文なし）が続く間を同じグループとする。
// 本文を持つ assistant と user メッセージはグループの区切りにする。
func groupConversationTools(messages []messageView, locales ...i18n.Locale) {
	locale := localeOf(locales...)
	owner := -1
	var runs []toolRunView
	flush := func() {
		if owner >= 0 {
			messages[owner].ToolGroups = groupTools(runs, locale)
		}
		owner, runs = -1, nil
	}
	for index := range messages {
		entry := &messages[index]
		if entry.Role != transcript.RoleAssistant || len(entry.Tools) == 0 {
			flush()
			continue
		}
		if owner >= 0 && entry.Empty {
			// 本文を持たない応答は、直前のグループへツールを移す。
			runs = append(runs, entry.Tools...)
			entry.Tools = nil
			continue
		}
		flush()
		owner = index
		runs = append(runs, entry.Tools...)
	}
	flush()
}

// groupTools は 1 メッセージ分のツール実行を 1 行の見出しにまとめる（案3）。
// 1 件のときもグループを返し、テンプレート側が個別行として描画する。
func groupTools(runs []toolRunView, locales ...i18n.Locale) []toolGroupView {
	locale := localeOf(locales...)
	if len(runs) == 0 {
		return nil
	}
	return []toolGroupView{buildToolGroup(runs, locale)}
}

// buildToolGroup は種別の内訳とグループ全体の状態を求める。
func buildToolGroup(runs []toolRunView, locales ...i18n.Locale) toolGroupView {
	locale := localeOf(locales...)
	group := toolGroupView{Runs: runs, State: "completed"}
	if len(runs) > 0 {
		group.ID = runs[0].ToolCallID
	}
	counts := make(map[string]int, len(runs))
	running := false
	var totalMS int64
	complete := true
	for _, run := range runs {
		counts[run.Kind]++
		if run.State == "running" {
			running = true
		}
		if run.Failed {
			group.Failed = true
			group.FailedCount++
		}
		if run.DurationMS == nil {
			complete = false
		} else {
			totalMS += *run.DurationMS
		}
	}
	// 1 件でも時間が不明なら、実際より短い合計を出さない。
	if complete && totalMS > 0 {
		group.DurationLabel = format.FormatDuration(totalMS)
	}
	for _, run := range runs {
		if run.StartedLabel != "" {
			group.StartedLabel = run.StartedLabel
			break
		}
	}
	for _, run := range slices.Backward(runs) {
		if run.EndedLabel != "" {
			group.EndedLabel = run.EndedLabel
			break
		}
	}
	switch {
	case len(runs) > 0 && group.FailedCount == len(runs):
		group.State = "failed"
	case group.Failed:
		// 一部だけの失敗は全体の失敗と区別する。実行中が残っていても部分失敗として見せる。
		group.State = "partial_failed"
	case running:
		group.State = "running"
	}
	parts := make([]string, 0, len(counts))
	for _, kind := range []string{agent.ToolKindSearch, agent.ToolKindRead, agent.ToolKindRun, agent.ToolKindEdit, agent.ToolKindWrite} {
		if counts[kind] > 0 {
			kindLabel := kind
			switch kind {
			case agent.ToolKindSearch:
				kindLabel = localized(locale, "tools.kind.search", kind)
			case agent.ToolKindRead:
				kindLabel = localized(locale, "tools.kind.read", kind)
			case agent.ToolKindRun:
				kindLabel = localized(locale, "tools.kind.run", kind)
			case agent.ToolKindEdit:
				kindLabel = localized(locale, "tools.kind.edit", kind)
			case agent.ToolKindWrite:
				kindLabel = localized(locale, "tools.kind.write", kind)
			}
			parts = append(parts, kindLabel+strconv.Itoa(counts[kind]))
		}
	}
	group.Label = strings.Join(parts, localized(locale, "views.group_separator", "・"))
	return group
}

// toolRuns は assistant の tool_calls を 1 行要約付きの表示へ変換する。
func toolRuns(raw *string) []toolRunView {
	calls := parseToolCalls(raw)
	if len(calls) == 0 {
		return nil
	}
	runs := make([]toolRunView, 0, len(calls))
	for _, call := range calls {
		runs = append(runs, toolRunView{
			ToolCallID: call.ID,
			Name:       agent.DisplayToolName(call.Function.Name, call.Function.Arguments),
			Summary:    agent.ToolSummary(call.Function.Name, call.Function.Arguments),
			Kind:       agent.ToolKind(call.Function.Name, call.Function.Arguments),
			State:      "running",
		})
	}
	return runs
}

// parseToolCalls は tool_calls_json を復元する。壊れていれば空を返す。
func parseToolCalls(raw *string) []transcript.ToolCall {
	if raw == nil || *raw == "" {
		return nil
	}
	var calls []transcript.ToolCall
	if err := json.Unmarshal([]byte(*raw), &calls); err != nil {
		return nil
	}
	return calls
}

// toolCallID は index 番目のツール呼び出し ID を返す。
func toolCallID(raw *string, index int) string {
	calls := parseToolCalls(raw)
	if index < 0 || index >= len(calls) {
		return ""
	}
	return calls[index].ID
}

// applyToolResult はツール結果を表示へ反映する。
// ツール出力は AI のメッセージではないため Markdown にしない（生テキストをエスケープのみ）。
// 例: `git status -sb` の行頭 `## ` が見出し化して大きくオレンジで表示されるのを防ぐ。
func applyToolResult(run *toolRunView, content string, durationMS *int64, startedAt, endedAt *time.Time, attachments []attachmentView) {
	if durationMS != nil {
		run.DurationMS = durationMS
		run.DurationLabel = format.FormatDuration(*durationMS)
	}
	if startedAt != nil {
		run.StartedAt = startedAt
		run.StartedLabel = startedAt.Local().Format("15:04")
	}
	if endedAt != nil {
		run.EndedAt = endedAt
		run.EndedLabel = endedAt.Local().Format("15:04")
	}
	run.Output = template.HTML(template.HTMLEscapeString(content))
	run.Attachments = attachments
	run.State = "completed"
	if exitCode, ok := trailingExitCode(content); ok {
		run.ExitCode = exitCode
		if exitCode != 0 {
			run.Failed = true
		}
	}
	if strings.HasPrefix(content, "ERROR: ") {
		run.Failed = true
	}
	if run.Failed {
		run.State = "failed"
	}
	if strings.Contains(content, "[truncated; full output:") {
		run.Truncated = true
	}
	if run.Failed {
		run.Preview = tailLines(content, toolOutputPreviewLines)
	}
}

// trailingExitCode は本文末尾の `exit code: N` を読む。
func trailingExitCode(content string) (int, bool) {
	const marker = "exit code: "
	_, after, ok := strings.CutLast(content, marker)
	if !ok {
		return 0, false
	}
	value := strings.TrimSpace(after)
	value = strings.TrimRight(value, "\n")
	exitCode, err := strconv.Atoi(value)
	if err != nil {
		return 0, false
	}
	return exitCode, true
}

// tailLines は末尾 count 行を返す。
func tailLines(text string, count int) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) > count {
		lines = lines[len(lines)-count:]
	}
	return strings.Join(lines, "\n")
}

// displayUserText は <context> ブロックを落とした表示用の本文を返す。
func displayUserText(content string) string {
	if _, after, ok := strings.CutLast(content, "</context>"); ok {
		content = after
	}
	return strings.TrimSpace(content)
}

// latestTurnError は最新ターンが失敗・中断で終わったときの表示用理由を返す。
// 正常完了・実行中、または過去ターンの失敗だけなら空。
func latestTurnError(turns []repository.Turn, locales ...i18n.Locale) string {
	locale := localeOf(locales...)
	if len(turns) == 0 {
		return ""
	}
	last := turns[len(turns)-1]
	switch last.Status {
	case repository.TurnError:
		if last.Error != nil && *last.Error != "" {
			return *last.Error
		}
		return localized(locale, "views.turn_failed", "ターンが失敗しました。")
	case repository.TurnStoppedMaxDuration, repository.TurnStoppedMaxCost:
		if last.Error != nil && *last.Error != "" {
			return *last.Error
		}
		return localized(locale, "views.turn_aborted", "ターンは中断しました。")
	default:
		return ""
	}
}

// buildFooter はターンの利用量からフッターを組み立てる（R-CST-4）。
//
// context は直前のモデル呼び出しの文脈サイズ（turns.context_tokens）を使う。
// prompt_tokens はターン中の全呼び出しの合算なので、文脈サイズには使わない。
// cache も直前呼び出しの cached / prompt で表し、セッション累計は使わない。
// contextWindow はモデルの文脈長。0 なら使用率は表示しない。
func buildFooter(turns []repository.Turn, messages []repository.Message, contextWindow int) footerView {
	footer := footerView{TurnCount: len(turns)}
	if len(turns) == 0 {
		return footer
	}
	cost, known := repository.SessionCost(turns)
	last := turns[len(turns)-1]
	context := last.ContextTokens
	cached := last.LastCachedTokens
	if context == 0 && cached == 0 {
		// 移行前のターンは列が無いので、残っているステータス行から読む。
		context, cached = statusContextAndCached(messages, last.Seq)
	}
	footer.ContextLabel = format.FormatTokens(context)
	footer.ContextPercentLabel = format.FormatPercent(context, contextWindow)
	footer.CachedLabel = format.FormatTokens(cached)
	footer.CachedHitLabel = format.FormatPercent(cached, last.LastPromptTokens)
	footer.CostLabel = format.FormatCost(cost, known)
	return footer
}

// statusContextAndCached はターンの最後のステータス行から文脈サイズと
// キャッシュ読取を読む（旧行はヒット率の分母になる prompt を持たない）。
//
// turns.context_tokens / last_*_tokens を保存していないターンの表示に使う。
// 読めなければ 0。ヒット率は分母が無い旧データでは空になる。
func statusContextAndCached(messages []repository.Message, turnSeq int) (context, cached int) {
	for _, message := range slices.Backward(messages) {
		if message.Role != transcript.RoleUser {
			continue
		}
		seq, ctxTokens, cachedTokens, ok := agent.StatusContextAndCached(message.Content)
		if !ok {
			continue
		}
		if seq != turnSeq {
			return 0, 0
		}
		return ctxTokens, cachedTokens
	}
	return 0, 0
}

// derefString は *string を空文字へ落とす。
func derefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// userMessageParts は content part を持つメッセージの表示本文と添付参照 ID を返す。
//
// content part 配列では、attachment://<id> だけの text part を本文から除いて添付として
// 表示する。文字列 content のメッセージは本文だけを返す（§4.13.4 / R-WEB-13）。
// 添付を持てるのは user と assistant の両方。
func userMessageParts(message repository.Message) (string, []string) {
	parts := parseContentParts(message.PartsJSON)
	if len(parts) == 0 {
		return message.Content, nil
	}
	var builder strings.Builder
	references := make([]string, 0, len(parts))
	for _, part := range parts {
		switch part.Type {
		case "text":
			if id, ok := attachment.ReferenceID(part.Text); ok {
				references = append(references, id)
				continue
			}
			builder.WriteString(part.Text)
		case "image_url":
			if part.ImageURL == nil {
				continue
			}
			if id, ok := attachment.ReferenceID(part.ImageURL.URL); ok {
				references = append(references, id)
			}
		}
	}
	return builder.String(), references
}

// attachmentViews は添付参照 ID を表示用の添付へ変換する。
// 削除済みなどでメタが無い参照は表示しない。
func attachmentViews(ids []string, byID map[string]repository.Attachment) []attachmentView {
	if len(ids) == 0 {
		return nil
	}
	views := make([]attachmentView, 0, len(ids))
	for _, id := range ids {
		record, ok := byID[id]
		if !ok {
			continue
		}
		entry := attachmentView{ID: record.ID, Kind: record.Kind, Filename: record.Filename}
		if record.Width != nil {
			entry.Width = *record.Width
		}
		if record.Height != nil {
			entry.Height = *record.Height
		}
		views = append(views, entry)
	}
	return views
}

// parseContentParts は parts_json を復元する。壊れていれば nil を返す。
func parseContentParts(raw *string) []transcript.Part {
	if raw == nil || *raw == "" {
		return nil
	}
	var parts []transcript.Part
	if err := json.Unmarshal([]byte(*raw), &parts); err != nil {
		return nil
	}
	return parts
}

// --- JSON DTO（JSON+Svelte5化計画 §4 / S1-1）---
//
// DTO は conversationView から変換する。HTML フィールドはサニタイズ済み前提で
// そのまま文字列として出す（§1.2-2）。エクスポートは JSON エンドポイントと
// S1-3 の初期データ埋め込みの両方で使うため大文字にする。

// ConversationDTO は GET /sessions/:id の Accept: application/json 応答。
type ConversationDTO struct {
	SessionID     string       `json:"session_id"`
	Messages      []MessageDTO `json:"messages"`
	Footer        FooterDTO    `json:"footer"`
	ActiveTurnID  string       `json:"active_turn_id"`
	ActiveTurnSeq int          `json:"active_turn_seq"`
	// TurnError は最新ターンが異常終了・中断したときの理由。正常完了・実行中なら空。
	TurnError string        `json:"turn_error"`
	Followups []FollowupDTO `json:"followups"`
}

// MessageDTO は 1 メッセージ。Seq+TurnID が安定識別子（§4.2）。
type MessageDTO struct {
	Seq    int    `json:"seq"`
	TurnID string `json:"turn_id"`
	Role   string `json:"role"`
	// Kind は表示種別。handoff_summary のとき専用の要約カードで描画する。
	Kind string `json:"kind,omitempty"`
	HTML string `json:"html"`
	// Markdown はコピー用の生本文（assistant の Markdown 原文）。それ以外は空で省略する。
	Markdown    string          `json:"markdown,omitempty"`
	Empty       bool            `json:"empty"`
	ToolGroups  []ToolGroupDTO  `json:"tool_groups"`
	Attachments []AttachmentDTO `json:"attachments"`
}

// ToolGroupDTO は連続ツール実行のまとめ。
type ToolGroupDTO struct {
	// ID は先頭 run の ToolCallID（§10-2）。キー付き描画の安定識別子。
	ID            string       `json:"id"`
	Runs          []ToolRunDTO `json:"runs"`
	Label         string       `json:"label"`
	State         string       `json:"state"`
	Failed        bool         `json:"failed"`
	FailedCount   int          `json:"failed_count"`
	DurationLabel string       `json:"duration_label"`
	StartedLabel  string       `json:"started_label"`
	EndedLabel    string       `json:"ended_label"`
}

// ToolRunDTO はツール実行 1 件。
type ToolRunDTO struct {
	ToolCallID    string          `json:"tool_call_id"`
	Name          string          `json:"name"`
	Summary       string          `json:"summary"`
	Kind          string          `json:"kind"`
	State         string          `json:"state"`
	ExitCode      int             `json:"exit_code"`
	DurationMS    *int64          `json:"duration_ms"`
	DurationLabel string          `json:"duration_label"`
	StartedAt     string          `json:"started_at"`
	EndedAt       string          `json:"ended_at"`
	StartedLabel  string          `json:"started_label"`
	EndedLabel    string          `json:"ended_label"`
	Failed        bool            `json:"failed"`
	Truncated     bool            `json:"truncated"`
	Output        string          `json:"output"`
	Preview       string          `json:"preview"`
	Attachments   []AttachmentDTO `json:"attachments,omitempty"`
}

// AttachmentDTO は表示用の添付 1 件。
type AttachmentDTO struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Filename string `json:"filename"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
}

// FooterDTO はフッター統計。
type FooterDTO struct {
	Provider            string `json:"provider"`
	Model               string `json:"model"`
	ContextLabel        string `json:"context_label"`
	ContextPercentLabel string `json:"context_percent_label"`
	CachedLabel         string `json:"cached_label"`
	CachedHitLabel      string `json:"cached_hit_label"`
	CostLabel           string `json:"cost_label"`
	TurnCount           int    `json:"turn_count"`
}

// FollowupDTO は追記キュー 1 件。ID が removeQueuedFollowup の対応付けに使う。
// Attachments は表示用の解決済み添付（§4.1）。AttachmentIDs も送信側の参照として残す。
type FollowupDTO struct {
	ID            string          `json:"id"`
	Text          string          `json:"text"`
	AttachmentIDs []string        `json:"attachment_ids"`
	Attachments   []AttachmentDTO `json:"attachments"`
}

// isRunningPartial は実行中ターンの部分保存行かを判定する。
//
// 部分保存は transcript に行を持たず「投影の末尾以降」に置かれる
// （SaveAssistantPartial の Seq = len(items)+len(pending)）。確定済み反復の
// assistant 行は投影内（Seq < fromSeq）にあるため、位置で区別する。
// ToolCallsJSON の有無だけでは確定行（本文のみ）と区別できない（projection.go）。
// ActiveTurnID が空のときは常に false（中断後は transcript 対象外の表示行として残す）。
func isRunningPartial(message repository.Message, activeTurnID string, fromSeq int) bool {
	if activeTurnID == "" || message.Role != transcript.RoleAssistant {
		return false
	}
	if derefString(message.TurnID) != activeTurnID {
		return false
	}
	return message.Seq >= fromSeq
}

// runningPartialFromSeq は実行中部分保存の開始位置を返す。
//
// 部分保存は最大1行で、投影の末尾にだけ在る: Upsert位置は len(items)+len(pending)
// であり、pending が確定すればその行が置き換わる。確定済み行が末尾に来た時点で
// 部分保存はもう無い（置き換え済み）。したがって対象は「末尾行が active の
// assistant 行で ToolCallsJSON が無い場合のその Seq」だけに限定する。
// これで投影内の本文のみの確定行（ToolCallsJSON=nil）を誤って落とさない。
func runningPartialFromSeq(messages []repository.Message, activeTurnID string) int {
	if activeTurnID == "" || len(messages) == 0 {
		return len(messages) + 1 // 除外なし
	}
	last := messages[len(messages)-1]
	if last.Role != transcript.RoleAssistant || derefString(last.TurnID) != activeTurnID {
		return len(messages) + 1
	}
	if last.ToolCallsJSON != nil && *last.ToolCallsJSON != "" {
		return len(messages) + 1
	}
	return last.Seq
}

// excludeRunningPartial は実行中ターンの部分保存行を除いたメッセージ列を返す（案 A: §4.3）。
//
// 部分保存は assistant 行（本文のみ、ToolCallsJSON なし）で、Seq は
// len(items)+len(pending) の位置に置かれる。確定済み反復の行はそれより手前にあり、
// 現在反復が確定すれば同位置が上書きされる。除外しても過去反復は欠落しない。
// 実行中の現在反復は snapshot で再構築するのが Svelte 側の責務（S1-2/S1-3）。
func excludeRunningPartial(messages []repository.Message, activeTurnID string) []repository.Message {
	if activeTurnID == "" {
		return messages
	}
	fromSeq := runningPartialFromSeq(messages, activeTurnID)
	filtered := make([]repository.Message, 0, len(messages))
	for _, message := range messages {
		if isRunningPartial(message, activeTurnID, fromSeq) {
			continue
		}
		filtered = append(filtered, message)
	}
	return filtered
}

// toDTO は会話ビューを JSON DTO へ変換する。呼び出し側は既に案 A で除外済みの
// view を渡すこと（Show が excludeRunningPartial を経た入力で buildConversation する）。
func toDTO(view conversationView) ConversationDTO {
	return conversationDTO(view)
}

// conversationDTO は DTO 変換本体。
func conversationDTO(view conversationView) ConversationDTO {
	dto := ConversationDTO{
		SessionID:     view.SessionID,
		ActiveTurnID:  view.ActiveTurnID,
		ActiveTurnSeq: view.ActiveTurnSeq,
		TurnError:     view.TurnError,
		Footer: FooterDTO{
			Provider:            view.Footer.Provider,
			Model:               view.Footer.Model,
			ContextLabel:        view.Footer.ContextLabel,
			ContextPercentLabel: view.Footer.ContextPercentLabel,
			CachedLabel:         view.Footer.CachedLabel,
			CachedHitLabel:      view.Footer.CachedHitLabel,
			CostLabel:           view.Footer.CostLabel,
			TurnCount:           view.Footer.TurnCount,
		},
	}
	for _, message := range view.Messages {
		entry := MessageDTO{
			Seq:      message.Seq,
			TurnID:   message.TurnID,
			Role:     message.Role,
			Kind:     message.Kind,
			HTML:     string(message.HTML),
			Markdown: message.RawText,
			Empty:    message.Empty,
		}
		for _, group := range message.ToolGroups {
			g := ToolGroupDTO{ID: group.ID, Label: group.Label, State: group.State, Failed: group.Failed, FailedCount: group.FailedCount, DurationLabel: group.DurationLabel, StartedLabel: group.StartedLabel, EndedLabel: group.EndedLabel}
			for _, run := range group.Runs {
				toolDTO := ToolRunDTO{
					ToolCallID: run.ToolCallID, Name: run.Name, Summary: run.Summary, Kind: run.Kind,
					State: run.State, ExitCode: run.ExitCode, DurationMS: run.DurationMS,
					DurationLabel: run.DurationLabel, StartedLabel: run.StartedLabel, EndedLabel: run.EndedLabel,
					Failed: run.Failed, Truncated: run.Truncated,
					Output: string(run.Output), Preview: run.Preview,
				}
				for _, att := range run.Attachments {
					toolDTO.Attachments = append(toolDTO.Attachments, AttachmentDTO(att))
				}
				if run.StartedAt != nil {
					toolDTO.StartedAt = run.StartedAt.Format(time.RFC3339Nano)
				}
				if run.EndedAt != nil {
					toolDTO.EndedAt = run.EndedAt.Format(time.RFC3339Nano)
				}
				g.Runs = append(g.Runs, toolDTO)
			}
			entry.ToolGroups = append(entry.ToolGroups, g)
		}
		for _, att := range message.Attachments {
			entry.Attachments = append(entry.Attachments, AttachmentDTO(att))
		}
		dto.Messages = append(dto.Messages, entry)
	}
	for _, item := range view.Followups {
		entry := FollowupDTO{ID: item.ID, Text: item.Text, AttachmentIDs: item.AttachmentIDs}
		for _, att := range item.Attachments {
			entry.Attachments = append(entry.Attachments, AttachmentDTO(att))
		}
		if entry.AttachmentIDs == nil {
			entry.AttachmentIDs = []string{}
		}
		if entry.Attachments == nil {
			entry.Attachments = []AttachmentDTO{}
		}
		dto.Followups = append(dto.Followups, entry)
	}
	if dto.Messages == nil {
		dto.Messages = []MessageDTO{}
	}
	if dto.Followups == nil {
		dto.Followups = []FollowupDTO{}
	}
	return dto
}

// followupViews は追記キューを表示用へ変換する（R-AGT-10）。
// 表示用添付は attachments から解決する（§4.1 FollowupDTO.Attachments）。
func followupViews(locale i18n.Locale, items []chat.Followup, attachments ...[]repository.Attachment) []followupView {
	if len(items) == 0 {
		return nil
	}
	byID := map[string]repository.Attachment{}
	if len(attachments) > 0 {
		for _, record := range attachments[0] {
			byID[record.ID] = record
		}
	}
	views := make([]followupView, 0, len(items))
	for _, item := range items {
		text := strings.TrimSpace(item.Text)
		if text == "" && len(item.AttachmentIDs) > 0 {
			text = localized(locale, "views.attachment_only", "（添付のみ）")
		}
		view := followupView{Text: text, ID: item.ID, AttachmentIDs: item.AttachmentIDs}
		if len(byID) > 0 {
			view.Attachments = attachmentViews(item.AttachmentIDs, byID)
		}
		views = append(views, view)
	}
	return views
}
