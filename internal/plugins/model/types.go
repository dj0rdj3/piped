// Package model defines plugins values independent of persistence.
package model

import hostmodel "piped/internal/hosts/model"

type PluginConfiguration struct {
	ID       string `json:"id"`
	PluginID string `json:"plugin_id"`
	Name     string `json:"name"`
}

type PluginSecrets struct {
	Version            int64           `json:"version"`
	Names              []string        `json:"secret_names"`
	VerifyCertificates map[string]bool `json:"verify_certificates"`
}

// PluginConnectionSnapshot carries private ciphertext and its matching trust
// policy. It is never a transport result.
type PluginConnectionSnapshot struct {
	Secrets            map[string][]byte
	VerifyCertificates map[string]bool
}

// PluginSecretChange carries ciphertext only. A nil value removes the named slot.
type PluginSecretChange struct {
	Name       string
	Ciphertext []byte
}

type PluginSchedule struct {
	Approval        string `json:"-"`
	Action          string `json:"action"`
	IntervalMinutes int    `json:"interval_minutes"`
	Enabled         bool   `json:"enabled"`
	Version         int64  `json:"version"`
	NextRun         int64  `json:"next_run"`
}

type PluginActionReport struct {
	Approval       string `json:"-"`
	ReviewRequired bool   `json:"review_required,omitempty"`
	Action         string `json:"action"`
	TargetID       string `json:"target_id"`
	Version        int64  `json:"version"`
	State          string `json:"state"`
	StartedAt      int64  `json:"started_at"`
	FinishedAt     int64  `json:"finished_at"`
	Notification   string `json:"notification"`
	RuntimeID      string `json:"-"`
}

type PluginReportOptions struct {
	Action        string `json:"action"`
	TargetID      string `json:"target_id"`
	TargetVersion int64  `json:"target_version"`
	Version       int64  `json:"version"`
}

type PluginHost struct {
	RemoteID string         `json:"remote_id"`
	Host     hostmodel.Host `json:"host"`
}

type PluginHostResult struct {
	Created int `json:"created"`
	Updated int `json:"updated"`
	Deleted int `json:"deleted"`
}
