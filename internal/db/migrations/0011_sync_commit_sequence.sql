ALTER TABLE sync_runs ADD COLUMN commit_seq INTEGER CHECK (commit_seq >= 1);
UPDATE sync_runs SET commit_seq = rowid;
CREATE UNIQUE INDEX idx_sync_runs_commit_seq ON sync_runs(commit_seq) WHERE commit_seq IS NOT NULL;

ALTER TABLE provider_profiles ADD COLUMN last_complete_watchlist_commit_seq INTEGER
    CHECK (last_complete_watchlist_commit_seq >= 1);

-- Keep the allocator's high-water mark across deletes and in-place restores.
-- Archive inserts with explicit sequences also advance a fresh database's counter.
CREATE TABLE sync_commit_sequence (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    last_value INTEGER NOT NULL CHECK (typeof(last_value) = 'integer' AND last_value >= 0)
);
INSERT INTO sync_commit_sequence (id, last_value)
SELECT 1, COALESCE(MAX(commit_seq), 0) FROM sync_runs;

CREATE TRIGGER advance_sync_commit_sequence AFTER INSERT ON sync_runs
WHEN NEW.commit_seq IS NOT NULL
BEGIN
    UPDATE sync_commit_sequence SET last_value = MAX(last_value, NEW.commit_seq) WHERE id = 1;
END;
