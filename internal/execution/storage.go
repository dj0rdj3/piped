package execution

import (
	"context"
	"time"

	"piped/internal/notifications"
	"piped/internal/store"
)

// These ports describe durable boundaries, not transport or SQL details. Failure
// tests can reproduce an exact boundary without corrupting a live schema.
type admissionStorage interface {
	AdmitRun(context.Context, store.Actor, store.RunAdmission) (store.Admission, error)
	CreateScheduledRun(context.Context, string, string, int64, int64, func() time.Time) (store.CreatedRun, error)
}

type resultStorage interface {
	SetRunHost(context.Context, string, string, string, string, *int) error
	FinishRun(context.Context, string, string) error
	FailUnlaunchedRun(context.Context, string) error
	AppendOutput(context.Context, string, string, []byte) error
}

// commandAuthority rechecks current session/key authority at control admission.
type commandAuthority interface {
	Authorize(context.Context, store.Actor, string) error
}

// History is the public read/stream port consumed by terminal transports.
type TerminalHistory interface {
	Run(context.Context, store.Actor, string) (store.Run, error)
	RunOutput(context.Context, store.Actor, string, string, int64) ([]store.OutputChunk, error)
	RunOutputBefore(context.Context, store.Actor, string, string, int64, int) ([]store.OutputChunk, bool, error)
	Authorize(context.Context, store.Actor, string) error
	WatchRun(string) (<-chan struct{}, func())
	WatchRunState(string) (<-chan struct{}, func())
}

func (e *Engine) TerminalHistory() TerminalHistory { return e.db }

// Repository combines complete execution operations. Concrete SQL pools stay in
// composition; application commands cannot start partial generic transactions.
// SQL ownership and reclamation handles remain infrastructure-owned resources.
type Repository interface {
	admissionStorage
	resultStorage
	commandAuthority
	maintenanceStorage
	TerminalHistory
	historyMaintenance
	notifications.Repository
	AcquireExecutionOwner(context.Context) (*store.ExecutionOwner, error)
	NewSQLiteReclaimer(context.Context) (*store.SQLiteReclaimer, error)
	RecoverRuns(context.Context) error
	Runs(context.Context, store.Actor, string) ([]store.Run, error)
	RunOutputTail(context.Context, store.Actor, string, string) ([]store.OutputChunk, bool, error)
	TrustedHostKey(context.Context, string, string, int) (string, error)
	ApproveHostKey(context.Context, store.Actor, string, string, int, string) error
}

type historyMaintenance interface {
	PurgeRuns(context.Context, int64) error
	CompressCompletedOutput(context.Context) error
}
