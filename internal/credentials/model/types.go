// Package model defines credentials values independent of persistence.
package model

// Credential contains only public metadata. Secret material is kept in a
// separate database column and is never selected by UI-facing queries.
type Credential struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	PublicKey     string `json:"public_key"`
	Fingerprint   string `json:"fingerprint"`
	Algorithm     string `json:"algorithm"`
	HasPassphrase bool   `json:"has_passphrase"`
	CreatedAt     int64  `json:"created_at"`
}
