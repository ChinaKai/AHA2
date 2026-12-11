package httpapi

import (
	"net/http"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func (s *Server) generalSettings(writer http.ResponseWriter, request *http.Request) {
	item, err := s.store.GeneralSettings(request.Context())
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "general_settings_failed")
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "general": item})
}

// updateGeneralSettings is a partial update: a key that is absent (or null)
// keeps the stored value, so the language select and the two desktop size
// selects can save independently. Every present key is validated before
// anything is written.
func (s *Server) updateGeneralSettings(writer http.ResponseWriter, request *http.Request) {
	// A pointer so a top-level JSON null (which would otherwise decode as an
	// empty patch and still bump updated_at and the audit) is rejected; null
	// inside the object still means "keep this field".
	var payload *struct {
		Language  *string `json:"language"`
		UIScale   *string `json:"ui_scale"`
		FontScale *string `json:"font_scale"`
	}
	if err := decodeJSON(request, &payload); err != nil || payload == nil {
		writeError(writer, http.StatusBadRequest, "invalid_json")
		return
	}
	patch := domain.GeneralSettingsPatch{UpdatedAt: time.Now().UTC()}
	if payload.Language != nil {
		// An empty language has always meant "auto".
		language := strings.TrimSpace(*payload.Language)
		if language != "" && language != domain.LanguageAuto &&
			language != domain.LanguageSimplified && language != domain.LanguageEnglish {
			writeError(writer, http.StatusBadRequest, "invalid_language")
			return
		}
		patch.Language = &language
	}
	if payload.UIScale != nil {
		if !domain.ValidUIScale(*payload.UIScale) {
			writeError(writer, http.StatusBadRequest, "invalid_ui_scale")
			return
		}
		patch.UIScale = payload.UIScale
	}
	if payload.FontScale != nil {
		if !domain.ValidFontScale(*payload.FontScale) {
			writeError(writer, http.StatusBadRequest, "invalid_font_scale")
			return
		}
		patch.FontScale = payload.FontScale
	}
	item, err := s.store.PatchGeneralSettings(request.Context(), patch)
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "update_general_settings_failed")
		return
	}
	s.audit(request, "general_settings.update", "general_settings", "1", map[string]any{
		"language": item.Language, "ui_scale": item.UIScale, "font_scale": item.FontScale,
	})
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "general": item})
}
