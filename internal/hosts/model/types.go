// Package model defines hosts values independent of persistence.
package model

// Host is public metadata only. Passwords are never selected by list queries.
type Host struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Address         string   `json:"address"`
	Port            int      `json:"port"`
	Username        string   `json:"username"`
	CredentialID    string   `json:"credential_id"`
	CredentialName  string   `json:"credential_name"`
	HasPassword     bool     `json:"has_password"`
	RunAsSudo       bool     `json:"run_as_sudo"`
	HasSudoPassword bool     `json:"has_sudo_password"`
	Tags            []string `json:"tags"`
	Version         int64    `json:"version"`
	CreatedAt       int64    `json:"created_at"`
}
