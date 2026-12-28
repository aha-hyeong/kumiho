package database

const volumesParentIndexSQL = `
	CREATE INDEX IF NOT EXISTS idx_volumes_parent ON volumes(parent_id, id);
`

func migrateVolumesParentIndex() error {
	_, err := DB.Exec(volumesParentIndexSQL)
	return err
}
