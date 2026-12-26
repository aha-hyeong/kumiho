package config

import (
	"path/filepath"
	"testing"
)

func TestLoadUsesDataDirForDefaultPaths(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	t.Setenv("DATABASE_PATH", "")
	t.Setenv("PLUGIN_DIR", "")
	t.Setenv("PLUGIN_REGISTRY_URL", "")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}

	if cfg.DatabasePath != filepath.Join(dir, "kumiho.db") {
		t.Fatalf("DatabasePath = %q", cfg.DatabasePath)
	}
	if cfg.PluginDir != filepath.Join(dir, "plugins") {
		t.Fatalf("PluginDir = %q", cfg.PluginDir)
	}
	if cfg.PluginRegistryURL != defaultPluginRegistryURL {
		t.Fatalf("PluginRegistryURL = %q, want %q", cfg.PluginRegistryURL, defaultPluginRegistryURL)
	}
}
