-- Fold ASCII case only, matching SQLite NOCASE without folding Unicode names.
CREATE TABLE users (
    id BIGINT PRIMARY KEY AUTO_INCREMENT,
    username VARCHAR(100) NOT NULL,
    password_hash TEXT NOT NULL,
    accent_color VARCHAR(16) NOT NULL DEFAULT 'lime' CHECK (accent_color IN ('lime', 'emerald', 'sky', 'violet', 'rose', 'amber')),
    terminal_font VARCHAR(32) NOT NULL DEFAULT 'system',
    terminal_font_size INTEGER NOT NULL DEFAULT 12 CHECK (terminal_font_size BETWEEN 10 AND 32),
    created_at BIGINT NOT NULL,
    name_key VARCHAR(100) GENERATED ALWAYS AS (REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(username, 'A', 'a'), 'B', 'b'), 'C', 'c'), 'D', 'd'), 'E', 'e'), 'F', 'f'), 'G', 'g'), 'H', 'h'), 'I', 'i'), 'J', 'j'), 'K', 'k'), 'L', 'l'), 'M', 'm'), 'N', 'n'), 'O', 'o'), 'P', 'p'), 'Q', 'q'), 'R', 'r'), 'S', 's'), 'T', 't'), 'U', 'u'), 'V', 'v'), 'W', 'w'), 'X', 'x'), 'Y', 'y'), 'Z', 'z')) STORED,
    UNIQUE (name_key)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
