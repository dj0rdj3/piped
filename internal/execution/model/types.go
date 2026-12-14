// Package model defines execution values independent of persistence.
package model

import (
	"errors"
	hostmodel "piped/internal/hosts/model"
	jobmodel "piped/internal/jobs/model"
	notificationmodel "piped/internal/notifications/model"
	"piped/internal/secrets"
)

// Connection contains ciphertext for internal workers only. It is never serialized.
type Connection struct {
	NotificationPolicy                 string
	Notifications                      []notificationmodel.NotificationTarget
	JobID                              string
	JobSecrets                         []jobmodel.JobSecret
	Environment                        []secrets.Variable
	Host                               hostmodel.Host
	RunAsSudo                          bool
	Password, SudoPassword, Credential []byte
}

type Run struct {
	Trigger       string    `json:"trigger"`
	ScheduledAt   int64     `json:"scheduled_at"`
	ID            string    `json:"id"`
	JobID         string    `json:"job_id"`
	JobName       string    `json:"job_name"`
	ExecutionMode string    `json:"execution_mode"`
	RunAsSudo     bool      `json:"run_as_sudo"`
	StopOnFailure bool      `json:"stop_on_failure"`
	Status        string    `json:"status"`
	StartedAt     int64     `json:"started_at"`
	FinishedAt    int64     `json:"finished_at"`
	Hosts         []RunHost `json:"hosts"`
}

type RunHost struct {
	HostID     string `json:"host_id"`
	Name       string `json:"name"`
	Address    string `json:"address"`
	Port       int    `json:"port"`
	Status     string `json:"status"`
	Message    string `json:"message"`
	ExitCode   *int   `json:"exit_code"`
	StartedAt  int64  `json:"started_at"`
	FinishedAt int64  `json:"finished_at"`
}

type OutputChunk struct {
	Offset int    `json:"offset,omitempty"`
	ID     int64  `json:"id"`
	Data   []byte `json:"data"`
}

type RunAdmission struct {
	ID, JobID, RequestID string
	Version              int64
}

type CreatedRun struct {
	Run         Run          `json:"run"`
	Job         jobmodel.Job `json:"-"`
	Connections []Connection `json:"-"`
}

type ExistingRun struct {
	Run Run `json:"run"`
}

type Admission interface {
	admission()
	PublicRun() Run
}

func (CreatedRun) admission()        {}
func (a CreatedRun) PublicRun() Run  { return a.Run }
func (ExistingRun) admission()       {}
func (a ExistingRun) PublicRun() Run { return a.Run }

// MarshalJSON prevents accidental transport or log encoding of private snapshots.
func (Connection) MarshalJSON() ([]byte, error) {
	return nil, errors.New("execution connection snapshots cannot be serialized")
}
