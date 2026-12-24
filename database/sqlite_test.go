package database

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gobackup/gobackup/config"
	"github.com/longbridgeapp/assert"
	"github.com/spf13/viper"
)

func TestSQLite_init(t *testing.T) {
	viper := viper.New()
	viper.Set("path", "/var/db/my.sqlite")

	base := newBase(
		config.ModelConfig{
			DumpPath: "/data/backups",
		},
		// Creating a new base object.
		config.SubConfig{
			Type:  "sqlite",
			Name:  "sqlite1",
			Viper: viper,
		},
	)

	db := &SQLite{
		Base: base,
	}

	err := db.init()
	assert.NoError(t, err)

	assert.Equal(t, db._dumpFilePath, "/data/backups/sqlite/sqlite1/my.sql")
	assert.Equal(t, db.buildArgs(), []string{"/var/db/my.sqlite", ".output /data/backups/sqlite/sqlite1/my.sql", ".dump"})
}

// fakeSQLite3 puts a `sqlite3` in PATH that writes the given dump and exits with 0.
func fakeSQLite3(t *testing.T, dump string) {
	t.Helper()

	dir := t.TempDir()
	assert.NoError(t, os.WriteFile(filepath.Join(dir, "dump.sql"), []byte(dump), 0600))
	script := "#!/bin/sh\ncat '" + dir + "/dump.sql' > \"${2#.output }\"\n"
	assert.NoError(t, os.WriteFile(filepath.Join(dir, "sqlite3"), []byte(script), 0700))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func performSQLite(t *testing.T, path string) error {
	t.Helper()

	viper := viper.New()
	viper.Set("path", path)
	base := newBase(
		config.ModelConfig{DumpPath: t.TempDir()},
		config.SubConfig{Type: "sqlite", Name: "sqlite1", Viper: viper},
	)
	db := &SQLite{Base: base}
	assert.NoError(t, db.init())

	return db.perform()
}

func TestSQLite_perform(t *testing.T) {
	path := filepath.Join(t.TempDir(), "my.sqlite")
	assert.NoError(t, os.WriteFile(path, nil, 0600))

	begin := "PRAGMA foreign_keys=OFF;\nBEGIN TRANSACTION;\n"

	fakeSQLite3(t, begin+"COMMIT;\n")
	assert.NoError(t, performSQLite(t, path))

	// The database is locked or damaged.
	fakeSQLite3(t, begin+"/**** ERROR: (5) database is locked *****/\nROLLBACK; -- due to errors\n")
	assert.EqualError(t, performSQLite(t, path), "SQLite dump of "+path+" is not complete, the database can be locked or damaged")

	// The dump stopped in the middle, and before the first byte.
	fakeSQLite3(t, begin+"INSERT INTO t VALUES('COMMIT;")
	assert.Error(t, performSQLite(t, path))
	fakeSQLite3(t, "")
	assert.Error(t, performSQLite(t, path))
}

func TestSQLite_perform_missingFile(t *testing.T) {
	fakeSQLite3(t, "PRAGMA foreign_keys=OFF;\nBEGIN TRANSACTION;\nCOMMIT;\n")

	path := filepath.Join(t.TempDir(), "missing.sqlite")
	assert.Error(t, performSQLite(t, path))

	_, err := os.Stat(path)
	assert.True(t, os.IsNotExist(err))
}
