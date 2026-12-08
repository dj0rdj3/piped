package access

import "piped/internal/problem"

var (
	ErrUnauthorized = problem.New(problem.Unauthorized, "session or credentials changed")
	ErrForbidden    = problem.New(problem.Forbidden, "API key does not permit this operation")
)
