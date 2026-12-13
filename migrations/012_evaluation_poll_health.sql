CREATE TABLE evaluation_poll_health (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    last_attempt_at TEXT,
    last_success_at TEXT,
    last_outcome TEXT NOT NULL DEFAULT 'never' CHECK (last_outcome IN ('never', 'in_progress', 'success', 'failure')),
    attempt_sequence INTEGER NOT NULL DEFAULT 0 CHECK (attempt_sequence >= 0)
);
INSERT INTO evaluation_poll_health(id, last_outcome) VALUES (1, 'never');
