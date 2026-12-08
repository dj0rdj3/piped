// Package access defines access values independent of persistence.
package access

type User struct {
	ID        int64        `json:"id"`
	Username  string       `json:"username"`
	CreatedAt int64        `json:"created_at"`
	Settings  UserSettings `json:"settings"`
}

type UserSettings struct {
	AccentColor      string `json:"accent_color"`
	TerminalFont     string `json:"terminal_font"`
	TerminalFontSize int    `json:"terminal_font_size"`
}

type APIKey struct {
	Purpose   string   `json:"-"`
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	UserID    int64    `json:"user_id"`
	Username  string   `json:"username"`
	Scopes    []string `json:"scopes"`
	CreatedAt int64    `json:"created_at"`
	ExpiresAt int64    `json:"expires_at"` // Zero means no expiration for personal keys.
}

// Actor carries one authentication origin. Plugin execution adds restrictions
// without changing that origin; cached scopes never authorize persistence.
type Actor struct {
	User
	passwordVersion [32]byte
	Identity        Identity `json:"-"`
	Scopes          []string `json:"-"`
}
