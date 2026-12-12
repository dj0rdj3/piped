CREATE TABLE update_guard (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    token_hash TEXT NOT NULL CHECK (length(token_hash) = 64)
);
