package httpserver

import (
	"net/http"

	"piped/internal/httpserver/response"
	"piped/internal/store"
)

// Software replacement is deliberately browser-session only. Personal and
// development API keys cannot upgrade the server or acquire updater privileges.
func (s *Server) updateStatus(w http.ResponseWriter, r *http.Request, actor store.Actor) error {
	if err := s.auth.Store.Authorize(r.Context(), actor, ""); err != nil {
		return err
	}
	status, err := s.config.Updates.Status(r.Context())
	if err != nil {
		return response.Fail(503, "Could not check for updates. Try again later.")
	}
	response.JSON(w, http.StatusOK, status)
	return nil
}

func (s *Server) startUpdate(w http.ResponseWriter, r *http.Request, actor store.Actor) error {
	var request struct {
		Version string `json:"version"`
	}
	if err := response.Decode(w, r, &request); err != nil {
		return err
	}
	if err := s.auth.Store.Authorize(r.Context(), actor, ""); err != nil {
		return err
	}
	if err := s.config.Updates.Start(r.Context(), request.Version); err != nil {
		return response.Fail(409, "Update unavailable or already running. Refresh and try again.")
	}
	response.JSON(w, http.StatusAccepted, map[string]bool{"accepted": true})
	return nil
}
