package storage

import (
	"errors"
	"fmt"
	"io/ioutil"
	"os"
	"path/filepath"
	"strings"

	"github.com/gobackup/gobackup/helper"
	"github.com/gobackup/gobackup/logger"
)

// Local storage
//
// type: local
// path: /data/backups
type Local struct {
	Base
	path string
}

func (s *Local) open() error {
	s.path = s.viper.GetString("path")
	if s.path == "" {
		return fmt.Errorf("Local `path` is required")
	}
	// Related path
	if !filepath.IsAbs(s.path) {
		s.path = filepath.Join(s.model.WorkDir, s.path)
	}
	return helper.MkdirP(s.path)
}

func (s *Local) close() {}

func (s *Local) upload(fileKey string) (err error) {
	logger := logger.Tag("Local")

	// Not s.archivePath: the cycler state is another file than the backup.
	// A directory is copied as a whole, s.fileKeys does not list its subdirectories.
	sourcePath := filepath.Join(filepath.Dir(s.archivePath), fileKey)
	targetPath := filepath.Join(s.path, fileKey)
	targetDir := filepath.Dir(targetPath)
	if err := helper.MkdirP(targetDir); err != nil {
		logger.Errorf("failed to mkdir %q, %v", targetDir, err)
		return err
	}

	if isDir(sourcePath) && isDir(targetPath) {
		// cp would put the source into the existing directory
		err = s.replaceDir(sourcePath, targetPath)
	} else {
		_, statErr := os.Lstat(targetPath)
		_, err = helper.Exec("cp", "-a", sourcePath, targetPath)
		if err != nil && errors.Is(statErr, os.ErrNotExist) && isDir(sourcePath) {
			// Or the next backup with this name would be mixed with a part of this one
			if err := os.RemoveAll(targetPath); err != nil {
				logger.Warnf("Failed to remove %s: %v", targetPath, err)
			}
		}
	}
	if err != nil {
		return err
	}
	logger.Info("Store succeeded", targetPath)
	return nil
}

// replaceDir replaces the backup in the targetPath directory with the one in sourcePath.
//
// The new backup is copied completely before the old one is touched, and an error
// brings the old one back. Files that no backup has put there are kept.
func (s *Local) replaceDir(sourcePath, targetPath string) error {
	logger := logger.Tag("Local")

	// Inside of the targetPath, which can be a mount point or a link to another disk
	tmpDir, err := os.MkdirTemp(targetPath, ".gobackup-tmp-*")
	if err != nil {
		return err
	}
	isTmpNeeded := false
	defer func() {
		if isTmpNeeded {
			return
		}
		if err := os.RemoveAll(tmpDir); err != nil {
			logger.Warnf("Failed to remove %s: %v", tmpDir, err)
		}
	}()

	newDir := filepath.Join(tmpDir, "new")
	if _, err := helper.Exec("cp", "-a", sourcePath, newDir); err != nil {
		return err
	}
	oldDir := filepath.Join(tmpDir, "old")
	if err := os.Mkdir(oldDir, 0750); err != nil {
		return err
	}

	newEntries, err := os.ReadDir(newDir)
	if err != nil {
		return err
	}
	oldEntries, err := os.ReadDir(targetPath)
	if err != nil {
		return err
	}

	backupKey := filepath.Base(targetPath)
	known := s.recordedEntries(backupKey)
	for _, e := range newEntries {
		known[e.Name()] = true
	}
	for _, dir := range []string{targetPath, filepath.Join(targetPath, backupKey)} {
		addChunks(known, dir, newEntries)
	}
	// Earlier versions copied the second backup into the first one: app/app.
	// With a cycler state the targetPath is also the path of another storage, and app/app its backup.
	if hasOnly(filepath.Join(targetPath, backupKey), known) && !helper.IsExistsPath(filepath.Join(targetPath, remoteStatePath)) {
		known[backupKey] = true
	}

	var moves [][2]string
	for _, e := range oldEntries {
		oldPath := filepath.Join(targetPath, e.Name())
		if known[e.Name()] {
			moves = append(moves, [2]string{oldPath, filepath.Join(oldDir, e.Name())})
		} else if oldPath != tmpDir {
			logger.Warnf("Keep %s: not recorded as part of an earlier backup", oldPath)
		}
	}
	for _, e := range newEntries {
		moves = append(moves, [2]string{filepath.Join(newDir, e.Name()), filepath.Join(targetPath, e.Name())})
	}

	for i, move := range moves {
		err := os.Rename(move[0], move[1])
		if err == nil {
			continue
		}
		for i--; i >= 0; i-- {
			if undoErr := os.Rename(moves[i][1], moves[i][0]); undoErr != nil {
				isTmpNeeded = true
				logger.Errorf("Failed to restore the previous backup, a part of it is in %s: %v", oldDir, undoErr)
			}
		}
		return err
	}
	return nil
}

// recordedEntries returns the names in the backup directory that the cycler knows from earlier runs.
func (s *Local) recordedEntries(backupKey string) map[string]bool {
	names := map[string]bool{}
	if s.cycler == nil {
		return names
	}

	// Not s.cycler: it loads the state itself after the upload
	state := Cycler{name: s.cycler.name}
	state.loadRemote(s, filepath.Join(cyclerPath, state.name+".json"), filepath.Join(remoteStatePath, state.name+".json"))
	for _, pkg := range state.packages {
		for _, key := range pkg.FileKeys {
			if name, ok := strings.CutPrefix(key, backupKey+"/"); ok {
				name, _, _ = strings.Cut(name, "/")
				names[name] = true
			}
		}
	}
	return names
}

// addChunks adds the names in dir that are chunks of the same archive as the new ones: app.tar-000.
// A chunk left behind would corrupt the archive, so this doesn't depend on the cycler state.
func addChunks(names map[string]bool, dir string, newEntries []os.DirEntry) {
	for _, e := range newEntries {
		i := strings.LastIndex(e.Name(), "-")
		if e.IsDir() || i < 0 {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, old := range entries {
			if !old.IsDir() && strings.HasPrefix(old.Name(), e.Name()[:i+1]) {
				names[old.Name()] = true
			}
		}
		// All chunks have the same prefix
		return
	}
}

// hasOnly reports whether path is a directory with no other entries than names.
func hasOnly(path string, names map[string]bool) bool {
	entries, err := os.ReadDir(path)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !names[e.Name()] {
			return false
		}
	}
	return true
}

func isDir(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

func (s *Local) delete(fileKey string) (err error) {
	targetPath := filepath.Join(s.path, fileKey)
	logger.Info("Deleting", targetPath)

	if err := os.Remove(targetPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}

	return nil
}

// List all files
func (s *Local) list(parent string) ([]FileItem, error) {
	remotePath := filepath.Join(s.path, parent)
	var items = []FileItem{}

	files, err := ioutil.ReadDir(remotePath)
	if err != nil {
		return nil, err
	}

	for _, file := range files {
		if !file.IsDir() {
			items = append(items, FileItem{
				Filename:     file.Name(),
				Size:         file.Size(),
				LastModified: file.ModTime(),
			})
		}
	}

	return items, nil
}

func (s *Local) download(fileKey string) (string, error) {
	return "", fmt.Errorf("Local is not support download")
}
