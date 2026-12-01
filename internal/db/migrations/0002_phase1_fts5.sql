-- External-content FTS5 trigram index over media_title_aliases and
-- AFTER INSERT/UPDATE/DELETE synchronization triggers (Design Doc Section 5.2).

CREATE VIRTUAL TABLE media_search_fts USING fts5(
    alias,
    normalized_alias,
    content='media_title_aliases',
    content_rowid='id',
    tokenize='trigram case_sensitive 0'
);

CREATE TRIGGER media_title_aliases_ai AFTER INSERT ON media_title_aliases BEGIN
    INSERT INTO media_search_fts(rowid, alias, normalized_alias)
    VALUES (new.id, new.alias, new.normalized_alias);
END;

CREATE TRIGGER media_title_aliases_ad AFTER DELETE ON media_title_aliases BEGIN
    INSERT INTO media_search_fts(media_search_fts, rowid, alias, normalized_alias)
    VALUES ('delete', old.id, old.alias, old.normalized_alias);
END;

CREATE TRIGGER media_title_aliases_au AFTER UPDATE ON media_title_aliases BEGIN
    INSERT INTO media_search_fts(media_search_fts, rowid, alias, normalized_alias)
    VALUES ('delete', old.id, old.alias, old.normalized_alias);
    INSERT INTO media_search_fts(rowid, alias, normalized_alias)
    VALUES (new.id, new.alias, new.normalized_alias);
END;
