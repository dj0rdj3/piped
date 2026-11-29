CREATE TABLE users (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    username TEXT NOT NULL UNIQUE COLLATE NOCASE,
    password_hash TEXT NOT NULL,
    accent_color VARCHAR(16) NOT NULL DEFAULT 'lime' CHECK (accent_color IN ('lime', 'emerald', 'sky', 'violet', 'rose', 'amber')),
    terminal_font VARCHAR(32) NOT NULL DEFAULT 'system',
    terminal_font_size INTEGER NOT NULL DEFAULT 12 CHECK (terminal_font_size BETWEEN 10 AND 32),
    created_at INTEGER NOT NULL
);
