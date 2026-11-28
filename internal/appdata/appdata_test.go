package appdata

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRelativeDirectoryCreatesDataUnderWorkingDirectory(t *testing.T) {
	workingDirectory := t.TempDir()
	t.Chdir(workingDirectory)

	directory, err := RelativeDirectory()
	if err != nil {
		t.Fatalf("get relative directory: %v", err)
	}
	if directory != "data" {
		t.Fatalf("relative directory = %q, want %q", directory, "data")
	}
	info, err := os.Stat(filepath.Join(workingDirectory, directory))
	if err != nil {
		t.Fatalf("stat relative directory: %v", err)
	}
	if !info.IsDir() {
		t.Fatalf("relative path is not a directory")
	}
}

func TestMigrateFileCopiesLegacyFileWithoutReplacingDestination(t *testing.T) {
	directory := t.TempDir()
	source := filepath.Join(directory, "legacy.json")
	target := filepath.Join(directory, "config", "cache.json")
	if err := os.WriteFile(source, []byte(`{"old":true}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := MigrateFile(source, target); err != nil {
		t.Fatalf("migrate file: %v", err)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read migrated file: %v", err)
	}
	if string(data) != `{"old":true}` {
		t.Fatalf("migrated contents = %q", data)
	}

	if err := os.WriteFile(source, []byte(`{"new":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := MigrateFile(source, target); err != nil {
		t.Fatalf("migrate over existing file: %v", err)
	}
	data, err = os.ReadFile(target)
	if err != nil {
		t.Fatalf("read destination after repeated migration: %v", err)
	}
	if string(data) != `{"old":true}` {
		t.Fatalf("existing destination was replaced: %q", data)
	}
}

func TestMigrateFileIgnoresMissingSource(t *testing.T) {
	target := filepath.Join(t.TempDir(), "config", "cache.json")
	if err := MigrateFile(filepath.Join(t.TempDir(), "missing.json"), target); err != nil {
		t.Fatalf("migrate missing source: %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("target should not exist, stat error = %v", err)
	}
}
