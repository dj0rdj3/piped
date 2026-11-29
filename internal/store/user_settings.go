package store

import (
	"context"

	"piped/internal/problem"
)

type UserSettings struct {
	AccentColor      string `json:"accent_color"`
	TerminalFont     string `json:"terminal_font"`
	TerminalFontSize int    `json:"terminal_font_size"`
}

func DefaultUserSettings() UserSettings {
	return UserSettings{AccentColor: "lime", TerminalFont: "system", TerminalFontSize: 12}
}

// SaveUserSettings always selects the owner from freshly checked authority.
// There is deliberately no caller-supplied target user ID.
func (s *Store) SaveUserSettings(ctx context.Context, actor Actor, settings UserSettings) error {
	switch settings.AccentColor {
	case "lime", "emerald", "sky", "violet", "rose", "amber":
	default:
		return problem.New(problem.Invalid, "select a supported accent color")
	}
	switch settings.TerminalFont {
	case "system", "dejavu", "liberation", "menlo", "consolas", "courier":
	default:
		return problem.New(problem.Invalid, "select a supported terminal font")
	}
	if settings.TerminalFontSize < 10 || settings.TerminalFontSize > 32 {
		return problem.New(problem.Invalid, "terminal font size must be between 10 and 32 pixels")
	}
	tx, err := s.beginAuthorized(ctx, actor, ScopeUsersWrite)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "UPDATE users SET accent_color = ?, terminal_font = ?, terminal_font_size = ? WHERE id = ?",
		settings.AccentColor, settings.TerminalFont, settings.TerminalFontSize, actor.ID); err != nil {
		return err
	}
	return tx.Commit()
}
