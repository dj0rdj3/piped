CREATE TABLE update_guard (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    token_hash VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL CHECK (length(token_hash) = 64)
) ENGINE=InnoDB;
