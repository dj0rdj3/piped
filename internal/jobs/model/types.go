// Package model defines jobs values independent of persistence.
package model

type JobSchedule struct {
	Cron    string `json:"cron"`
	Enabled bool   `json:"enabled"`
}

type Job struct {
	NotificationPolicy    string         `json:"notification_policy"`
	NotificationTargetIDs []string       `json:"notification_target_ids"`
	LatestRun             *JobRunSummary `json:"latest_run,omitempty"`
	Schedule              *JobSchedule   `json:"schedule"`
	SecretNames           []string       `json:"secret_names"`
	ID                    string         `json:"id"`
	Name                  string         `json:"name"`
	Script                string         `json:"script"`
	HostIDs               []string       `json:"host_ids"`
	HostTags              []string       `json:"host_tags"`
	ExcludedHostIDs       []string       `json:"excluded_host_ids"`
	ExecutionMode         string         `json:"execution_mode"`
	RunAsSudo             bool           `json:"run_as_sudo"`
	StopOnFailure         bool           `json:"stop_on_failure"`
	Version               int64          `json:"version"`
	CreatedAt             int64          `json:"created_at"`
}

type JobRunSummary struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	StartedAt int64  `json:"started_at"`
}

// JobCopy identifies the version reviewed in the duplication form.
type JobCopy struct {
	ID      string `json:"id"`
	Version int64  `json:"version"`
}

type JobSecret struct {
	Name       string `json:"-"`
	Ciphertext []byte `json:"-"`
}

const MaxJobHosts = 1000
