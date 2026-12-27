package storage

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gobackup/gobackup/config"
	"github.com/longbridgeapp/assert"
	"github.com/spf13/viper"
)

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(root, name)
		assert.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
		assert.NoError(t, os.WriteFile(path, []byte(content), 0644))
	}
}

// readTree returns the files in root, without the cycler state. An empty directory has a `/` suffix.
func readTree(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, _ := filepath.Rel(root, path)
		if e.IsDir() {
			if e.Name() == remoteStatePath {
				return filepath.SkipDir
			}
			if entries, _ := os.ReadDir(path); len(entries) == 0 {
				files[name+"/"] = ""
			}
			return nil
		}
		content, err := os.ReadFile(path)
		files[name] = string(content)
		return err
	})
	assert.NoError(t, err)
	return files
}

// localBackup returns the storage path, and a function that runs a backup of the files to it.
func localBackup(t *testing.T, keep int) (string, func(name string, files map[string]string) error) {
	t.Helper()
	originalCyclerPath := cyclerPath
	cyclerPath = t.TempDir()
	t.Cleanup(func() { cyclerPath = originalCyclerPath })

	storagePath := t.TempDir()
	v := viper.New()
	v.Set("path", storagePath)
	v.Set("keep", keep)
	return storagePath, func(name string, files map[string]string) error {
		dir := t.TempDir()
		writeTree(t, dir, files)
		return runModel(config.ModelConfig{Name: "app"}, filepath.Join(dir, name), config.SubConfig{Name: "s", Type: "local", Viper: v})
	}
}

// With compression disabled every backup has the name of the model.
func TestLocal_replace_same_name(t *testing.T) {
	for _, keep := range []int{0, 1, 3} {
		storagePath, backup := localBackup(t, keep)
		for _, run := range []string{"1", "2", "3"} {
			files := map[string]string{
				"app/archive.tar":         "archive-" + run,
				"app/sqlite/lite/lite.db": "dump-" + run,
			}
			if run == "1" {
				files["app/sqlite/removed/removed.db"] = "dump-1"
			}
			assert.NoError(t, backup("app", files))
			assert.Equal(t, files, readTree(t, storagePath))
		}
	}
}

// Chunks of an earlier backup must not stay behind the last chunk of the new one.
func TestLocal_replace_split_same_name(t *testing.T) {
	storagePath, backup := localBackup(t, 0)
	assert.NoError(t, backup("daily", map[string]string{
		"daily/daily.tar-000": "a1", "daily/daily.tar-001": "a2", "daily/daily.tar-002": "a3",
	}))
	files := map[string]string{"daily/daily.tar-000": "b1", "daily/daily.tar-001": "b2"}
	assert.NoError(t, backup("daily", files))
	assert.Equal(t, files, readTree(t, storagePath))

	// Also without a cycler state that lists them
	storagePath, backup = localBackup(t, 0)
	writeTree(t, storagePath, map[string]string{
		"daily/daily.tar-000": "a1", "daily/daily.tar-001": "a2", "daily/daily.tar-002": "a3",
		"daily/daily/daily.tar-000": "c1", "daily/daily/daily.tar-001": "c2", "daily/daily/daily.tar-002": "c3",
	})
	assert.NoError(t, backup("daily", files))
	assert.Equal(t, files, readTree(t, storagePath))
}

func TestLocal_different_names(t *testing.T) {
	storagePath, backup := localBackup(t, 2)
	for _, run := range []string{"1", "2", "3"} {
		assert.NoError(t, backup(run, map[string]string{run + "/" + run + ".tar-000": run, run + "/" + run + ".tar-001": run}))
	}
	assert.Equal(t, map[string]string{
		"2/2.tar-000": "2", "2/2.tar-001": "2", "3/3.tar-000": "3", "3/3.tar-001": "3",
	}, readTree(t, storagePath))

	storagePath, backup = localBackup(t, 0)
	assert.NoError(t, backup("app.tar", map[string]string{"app.tar": "1"}))
	assert.NoError(t, backup("app.tar", map[string]string{"app.tar": "2"}))
	assert.Equal(t, map[string]string{"app.tar": "2"}, readTree(t, storagePath))
}

// Earlier versions left the newest backup in app/app.
func TestLocal_replace_nested(t *testing.T) {
	storagePath, backup := localBackup(t, 0)
	writeTree(t, storagePath, map[string]string{
		"app/archive.tar": "1", "app/sqlite/lite/lite.db": "1",
		"app/app/archive.tar": "2", "app/app/sqlite/lite/lite.db": "2",
	})
	files := map[string]string{"app/archive.tar": "3", "app/sqlite/lite/lite.db": "3"}
	assert.NoError(t, backup("app", files))
	assert.Equal(t, files, readTree(t, storagePath))
}

// The directory can also be the path of another storage.
func TestLocal_replace_keeps_other_files(t *testing.T) {
	storagePath, backup := localBackup(t, 1)
	others := map[string]string{"app/2026.12.01.tar.gz": "other", "app/app/2026.12.01.tar.gz": "other"}
	writeTree(t, storagePath, others)
	for _, run := range []string{"1", "2"} {
		assert.NoError(t, backup("app", map[string]string{"app/archive.tar": run}))
		expected := map[string]string{"app/archive.tar": run}
		for name, content := range others {
			expected[name] = content
		}
		assert.Equal(t, expected, readTree(t, storagePath))
	}
}

// A storage in /b/app that has a backup of the same model in /b/app/app, next to one in /b.
func TestLocal_replace_keeps_nested_storage(t *testing.T) {
	storagePath, backup := localBackup(t, 0)
	nested := map[string]string{"app/app/archive.tar": "other", "app/.gobackup-state/app_s2.json": "[]"}
	writeTree(t, storagePath, nested)
	assert.NoError(t, backup("app", map[string]string{"app/archive.tar": "1"}))
	assert.Equal(t, map[string]string{"app/archive.tar": "1", "app/app/archive.tar": "other"}, readTree(t, storagePath))
	assert.True(t, fileExists(filepath.Join(storagePath, "app/.gobackup-state/app_s2.json")))
}

func TestLocal_replace_linked_directory(t *testing.T) {
	storagePath, backup := localBackup(t, 0)
	disk := t.TempDir()
	assert.NoError(t, os.Symlink(disk, filepath.Join(storagePath, "app")))
	for _, run := range []string{"1", "2"} {
		assert.NoError(t, backup("app", map[string]string{"app/archive.tar": run}))
	}
	assert.Equal(t, map[string]string{"archive.tar": "2"}, readTree(t, disk))
}

func TestLocal_replace_copy_fails(t *testing.T) {
	storagePath, backup := localBackup(t, 1)
	files := map[string]string{"app/archive.tar": "1", "app/sqlite/lite/lite.db": "1"}
	assert.NoError(t, backup("app", files))

	breakCp(t)
	err := backup("app", map[string]string{"app/archive.tar": "2", "app/sqlite/lite/lite.db": "2"})
	assert.NotNil(t, err)
	assert.True(t, strings.Contains(err.Error(), "No space left on device"))
	assert.Equal(t, files, readTree(t, storagePath))
}

func TestLocal_first_copy_fails(t *testing.T) {
	storagePath, backup := localBackup(t, 1)
	breakCp(t)
	assert.NotNil(t, backup("app", map[string]string{"app/archive.tar": "1"}))
	assert.False(t, fileExists(filepath.Join(storagePath, "app")))

	// A link to a disk that is not mounted stays
	link := filepath.Join(storagePath, "app")
	assert.NoError(t, os.Symlink(filepath.Join(storagePath, "missing"), link))
	assert.NotNil(t, backup("app", map[string]string{"app/archive.tar": "1"}))
	_, err := os.Lstat(link)
	assert.NoError(t, err)
}

// breakCp replaces cp with one that stops halfway, like on a full disk.
func breakCp(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\nfor target; do :; done\nmkdir -p \"$target\"\necho 2 > \"$target/archive.tar\"\necho 'No space left on device' >&2\nexit 1\n"
	assert.NoError(t, os.WriteFile(filepath.Join(bin, "cp"), []byte(script), 0755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestLocal_replace_move_fails(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can move every directory")
	}
	storagePath, backup := localBackup(t, 1)
	files := map[string]string{"app/archive.tar": "1", "app/sqlite/lite/lite.db": "1"}
	assert.NoError(t, backup("app", files))

	// A read-only directory can't be moved into another one
	dumpPath := filepath.Join(storagePath, "app", "sqlite")
	assert.NoError(t, os.Chmod(dumpPath, 0500))
	defer os.Chmod(dumpPath, 0755)

	assert.NotNil(t, backup("app", map[string]string{"app/archive.tar": "2", "app/sqlite/lite/lite.db": "2"}))
	assert.Equal(t, files, readTree(t, storagePath))
}
