package httpserver

import (
	"net/http"

	"piped/internal/httpserver/response"
	"piped/internal/store"
)

func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request, actor store.Actor) error {
	var settings store.UserSettings
	if err := response.Decode(w, r, &settings); err != nil {
		return err
	}
	if err := s.auth.Store.SaveUserSettings(r.Context(), actor, settings); err != nil {
		return err
	}
	response.JSON(w, http.StatusOK, map[string]any{"settings": settings})
	return nil
}
