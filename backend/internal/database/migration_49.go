package database

const volumesParentIndexSQL = `
	DROP INDEX IF EXISTS idx_volumes_parent;
	CREATE INDEX idx_volumes_parent ON volumes(parent_id, id) WHERE parent_id IS NOT NULL;
	INSERT INTO server_settings (key, value) VALUES ('series_list_revision', '1') ON CONFLICT(key) DO NOTHING;
	CREATE TRIGGER IF NOT EXISTS trg_series_rev_insert AFTER INSERT ON series
	BEGIN
		UPDATE server_settings SET value = CAST(CAST(value AS INTEGER) + 1 AS TEXT) WHERE key = 'series_list_revision';
	END;
	CREATE TRIGGER IF NOT EXISTS trg_series_rev_update AFTER UPDATE ON series
	BEGIN
		UPDATE server_settings SET value = CAST(CAST(value AS INTEGER) + 1 AS TEXT) WHERE key = 'series_list_revision';
	END;
	CREATE TRIGGER IF NOT EXISTS trg_series_rev_delete AFTER DELETE ON series
	BEGIN
		UPDATE server_settings SET value = CAST(CAST(value AS INTEGER) + 1 AS TEXT) WHERE key = 'series_list_revision';
	END;
	CREATE TRIGGER IF NOT EXISTS trg_series_metadata_rev_insert AFTER INSERT ON series_metadata
	BEGIN
		UPDATE server_settings SET value = CAST(CAST(value AS INTEGER) + 1 AS TEXT) WHERE key = 'series_list_revision';
	END;
	CREATE TRIGGER IF NOT EXISTS trg_series_metadata_rev_update AFTER UPDATE ON series_metadata
	BEGIN
		UPDATE server_settings SET value = CAST(CAST(value AS INTEGER) + 1 AS TEXT) WHERE key = 'series_list_revision';
	END;
	CREATE TRIGGER IF NOT EXISTS trg_series_metadata_rev_delete AFTER DELETE ON series_metadata
	BEGIN
		UPDATE server_settings SET value = CAST(CAST(value AS INTEGER) + 1 AS TEXT) WHERE key = 'series_list_revision';
	END;
	CREATE TRIGGER IF NOT EXISTS trg_volumes_thumb_rev_update AFTER UPDATE OF thumbnail_path, thumbnail_version ON volumes
	BEGIN
		UPDATE server_settings SET value = CAST(CAST(value AS INTEGER) + 1 AS TEXT) WHERE key = 'series_list_revision';
	END;
`

func migrateVolumesParentIndex() error {
	_, err := DB.Exec(volumesParentIndexSQL)
	return err
}
