// Package terminal streams authenticated SSH terminal output and input.
package terminal

import (
	"context"
	"sync"
	"time"

	"piped/internal/execution"
	"piped/internal/store"
)

type terminalStore interface {
	Run(context.Context, store.Actor, string) (store.Run, error)
	RunOutput(context.Context, store.Actor, string, string, int64) ([]store.OutputChunk, error)
	RunOutputBefore(context.Context, store.Actor, string, string, int64, int) ([]store.OutputChunk, bool, error)
	Authorize(context.Context, store.Actor, string) error
	WatchRun(string) (<-chan struct{}, func())
	WatchRunState(string) (<-chan struct{}, func())
}

type terminalExecutions interface {
	Done() <-chan struct{}
	Pending(context.Context, store.Actor, string) ([]execution.HostKey, error)
	Input(context.Context, store.Actor, execution.InputRequest) error
}

type Handler struct {
	store          terminalStore
	executions     terminalExecutions
	origin         string
	allow          func(string, time.Time) bool
	terminalMu     sync.Mutex
	terminalCounts map[string]int
	terminalTotal  int
}

func New(db terminalStore, engine *execution.Engine, origin string, allow func(string, time.Time) bool) *Handler {
	return &Handler{store: db, executions: engine, origin: origin, allow: allow}
}
