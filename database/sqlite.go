package database

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/gobackup/gobackup/helper"
	"github.com/gobackup/gobackup/logger"
)

// SQLite database
//
// type: sqlite
// path:
type SQLite struct {
	Base
	path     string
	database string

	_dumpFilePath string
}

func (db *SQLite) init() error {
	viper := db.viper

	db.path = helper.ExplandHome(viper.GetString("path"))

	if len(db.path) == 0 {
		return fmt.Errorf("SQLite `path` is required, you must special the path of the `.sqlite3` file")
	}

	db.database = strings.TrimSuffix(filepath.Base(db.path), filepath.Ext(db.path))

	db._dumpFilePath = filepath.Join(db.dumpPath, db.database+".sql")

	return nil
}

func (db *SQLite) buildArgs() []string {
	args := []string{
		db.path,
		fmt.Sprintf(".output %s", db._dumpFilePath),
		".dump",
	}
	return args
}

func (db *SQLite) perform() error {
	logger := logger.Tag("SQLite")

	logger.Info("-> Dumping SQLite...")
	// sqlite3 creates an empty database when the file does not exist.
	if !strings.HasPrefix(db.path, "file:") {
		if _, err := os.Stat(db.path); err != nil {
			return fmt.Errorf("SQLite database file error: %w", err)
		}
	}

	if _, err := helper.Exec("sqlite3", db.buildArgs()...); err != nil {
		return err
	}
	if err := db.checkDump(); err != nil {
		return err
	}

	logger.Info("dump path:", db._dumpFilePath)
	return nil
}

// checkDump makes sure that the dump is complete.
//
// `.dump` exits with 0 even if the database is locked or damaged. In this case
// the last line is `ROLLBACK; -- due to errors` and not `COMMIT;`.
func (db *SQLite) checkDump() error {
	f, err := os.Open(db._dumpFilePath)
	if err != nil {
		return fmt.Errorf("SQLite dump failed: %w", err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("SQLite dump failed: %w", err)
	}

	tail := make([]byte, min(info.Size(), 64))
	if _, err := f.ReadAt(tail, info.Size()-int64(len(tail))); err != nil && err != io.EOF {
		return fmt.Errorf("SQLite dump failed: %w", err)
	}

	lines := strings.Split(strings.TrimSpace(string(tail)), "\n")
	if last := strings.TrimSpace(lines[len(lines)-1]); last != "COMMIT;" {
		return fmt.Errorf("SQLite dump of %s is not complete, the database can be locked or damaged", db.path)
	}

	return nil
}
