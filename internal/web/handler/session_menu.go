package handler

import (
	"net/http"

	"github.com/labstack/echo/v5"

	"freeman/internal/web/render"
)

// sessionMenuResponse は GET /session-menu の応答。
type sessionMenuResponse struct {
	Groups []sessionMenuGroupDTO `json:"groups"`
}

// sessionMenuGroupDTO は cwd ごとのまとまり。
// Label はメニューのフォルダ一覧に出す短い名前（重複時は親要素付き）、
// Path はフルパス（title 属性の補足用）。
type sessionMenuGroupDTO struct {
	Label string              `json:"label"`
	Path  string              `json:"path"`
	Rows  []sessionMenuRowDTO `json:"rows"`
}

// sessionMenuRowDTO はメニューのセッション 1 行。
type sessionMenuRowDTO struct {
	ID             string `json:"id"`
	Title          string `json:"title"`
	UpdatedAtLabel string `json:"updated_at_label"`
}

// MenuJSON はヘッダーの既存セッションメニュー用に、cwd ごとの最新セッション
// （各最大 session_menu.max_per_cwd 件）を JSON で返す。閲覧中のセッション自身・
// ゴミ箱行き・一時・子セッションは含めない。
func (h *Sessions) MenuJSON(c *echo.Context) error {
	rows, err := h.service.SessionMenuSessions(c.Request().Context(), c.Param("id"))
	if err != nil {
		return err
	}
	groups := groupSessionsByCWD(rows, h.pages.localeValue())
	sortCWDGroupsByLatestSession(groups)
	out := make([]sessionMenuGroupDTO, 0, len(groups))
	for _, group := range groups {
		dto := sessionMenuGroupDTO{
			Label: group.Label,
			Path:  group.Path,
			Rows:  make([]sessionMenuRowDTO, 0, len(group.Rows)),
		}
		for _, row := range group.Rows {
			dto.Rows = append(dto.Rows, sessionMenuRowDTO{
				ID:             row.ID,
				Title:          row.Title,
				UpdatedAtLabel: render.TimeAgoAt(row.UpdatedAt, h.pages.localeValue()),
			})
		}
		out = append(out, dto)
	}
	return c.JSON(http.StatusOK, sessionMenuResponse{Groups: out})
}
