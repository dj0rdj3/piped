package response

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"

	"piped/internal/auth"
	"piped/internal/problem"
	"piped/internal/store"
)

type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string              { return e.Message }
func Fail(status int, message string) error { return &Error{Status: status, Message: message} }

func PublicError(err error) *Error {
	var public *Error
	if failure, ok := problem.As(err); ok {
		status := map[problem.Kind]int{
			problem.Invalid:      400,
			problem.Unauthorized: 401,
			problem.Forbidden:    403,
			problem.Missing:      404,
			problem.Conflict:     409,
			problem.Unavailable:  503,
			problem.Uncertain:    503,
		}[failure.Kind()]
		if status != 0 {
			public = &Error{status, failure.Error()}
		}
	}
	switch {
	case public != nil:
	case errors.As(err, &public):
	case errors.Is(err, auth.ErrCredentials):
		public = &Error{401, "invalid username or password"}
	case errors.Is(err, auth.ErrPassword):
		public = &Error{400, "password must contain 8-128 characters"}
	case errors.Is(err, auth.ErrUsername):
		public = &Error{400, "username must be 3-64 lowercase letters, digits, dots, underscores, or hyphens"}
	case errors.Is(err, auth.ErrBusy):
		public = &Error{503, "authentication is busy; try again shortly"}
	case errors.Is(err, context.DeadlineExceeded):
		public = &Error{503, "request timed out; try again"}
	case errors.Is(err, auth.ErrAPIKeyInput):
		public = &Error{400, "use a name, valid scopes, and a supported expiry"}
	default:
		public = &Error{500, "request failed; try again"}
	}
	return public
}

func WriteError(w http.ResponseWriter, err error, logger *slog.Logger) {
	public := PublicError(err)
	if public.Status == 500 {
		logger.Error("request failed", "error", err)
	}
	if public.Status == 503 {
		w.Header().Set("Retry-After", "2")
	}
	payload := map[string]string{"error": public.Message}
	var coded *problem.Error
	if errors.As(err, &coded) && coded.Code() != "" {
		payload["code"] = coded.Code()
	}
	JSON(w, public.Status, payload)
}

func Decode(w http.ResponseWriter, r *http.Request, target any) error {
	return DecodeLimit(w, r, target, 16*1024)
}

func DecodeLimit(w http.ResponseWriter, r *http.Request, target any, limit int64) error {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return Fail(415, "Content-Type must be application/json")
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	reader := bufio.NewReader(r.Body)
	var first byte
	for {
		first, err = reader.ReadByte()
		if err != nil {
			return Fail(400, "invalid JSON request")
		}
		if first != ' ' && first != '\t' && first != '\r' && first != '\n' {
			break
		}
	}
	if first != '{' {
		return Fail(400, "request must contain one JSON object")
	}
	d := json.NewDecoder(io.MultiReader(bytes.NewReader([]byte{first}), reader))
	d.DisallowUnknownFields()
	if err := d.Decode(target); err != nil {
		return Fail(400, "invalid JSON request")
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return Fail(400, "request must contain one JSON object")
	}
	return nil
}

func JSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

type Endpoint func(http.ResponseWriter, *http.Request, store.Actor) error

type Route struct {
	Method, Path, Scope string
	Handler             Endpoint
}
