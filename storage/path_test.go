package storage

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/longbridgeapp/assert"
	"github.com/spf13/viper"
)

func TestLocal_list_confinement(t *testing.T) {
	root := t.TempDir()
	baseDir := filepath.Join(root, "backups")
	subDir := filepath.Join(baseDir, "2026")
	siblingDir := filepath.Join(root, "backups-other")

	assert.NoError(t, os.MkdirAll(subDir, 0755))
	assert.NoError(t, os.MkdirAll(siblingDir, 0755))
	assert.NoError(t, os.WriteFile(filepath.Join(baseDir, "a.tar.gz"), []byte("a"), 0644))
	assert.NoError(t, os.WriteFile(filepath.Join(subDir, "b.tar.gz"), []byte("b"), 0644))
	assert.NoError(t, os.WriteFile(filepath.Join(siblingDir, "secret.tar.gz"), []byte("s"), 0644))

	s := &Local{path: baseDir}

	items, err := s.list("/")
	assert.NoError(t, err)
	assert.Equal(t, 1, len(items))
	assert.Equal(t, "a.tar.gz", items[0].Filename)

	subItems, err := s.list("2026")
	assert.NoError(t, err)
	assert.Equal(t, 1, len(subItems))
	assert.Equal(t, "b.tar.gz", subItems[0].Filename)

	for _, bad := range []string{"..", "../", "../backups-other", "/../backups-other", "../../etc"} {
		_, err := s.list(bad)
		assert.NotNil(t, err)
	}
}

func TestLocal_delete_confinement(t *testing.T) {
	root := t.TempDir()
	baseDir := filepath.Join(root, "backups")
	siblingDir := filepath.Join(root, "backups-other")
	secretFile := filepath.Join(siblingDir, "secret.tar.gz")

	assert.NoError(t, os.MkdirAll(baseDir, 0755))
	assert.NoError(t, os.MkdirAll(siblingDir, 0755))
	assert.NoError(t, os.WriteFile(secretFile, []byte("s"), 0644))

	s := &Local{path: baseDir}

	assert.NotNil(t, s.delete("../backups-other/secret.tar.gz"))
	_, statErr := os.Stat(secretFile)
	assert.NoError(t, statErr)
}

func TestConfineRemoteKey(t *testing.T) {
	assert.NoError(t, confineRemoteKey("backups", "backups/2026.tar.gz"))
	assert.NoError(t, confineRemoteKey("backups", "backups/sub/2026.tar.gz"))
	assert.NoError(t, confineRemoteKey("/backups/", "/backups/2026.tar.gz"))
	assert.NoError(t, confineRemoteKey("", "2026.tar.gz"))

	for _, bad := range []string{
		"",
		"other/secret.tar.gz",
		"backups-other/secret.tar.gz",
		"backups/../other/secret.tar.gz",
		"../secret.tar.gz",
		`backups\..\other\secret.tar.gz`,
	} {
		assert.NotNil(t, confineRemoteKey("backups", bad))
	}

	assert.NotNil(t, confineRemoteKey("", "../secret.tar.gz"))
	assert.NotNil(t, confineRemoteKey("", ""))
}

func TestS3_download_confinement(t *testing.T) {
	v := viper.New()
	v.Set("bucket", "test-bucket")
	v.Set("path", "backups")
	v.Set("access_key_id", "test")
	v.Set("secret_access_key", "test")

	s := &S3{Base: Base{viper: v}}
	assert.NoError(t, s.open())

	url, err := s.download("backups/2026.tar.gz")
	assert.NoError(t, err)
	assert.NotEqual(t, "", url)

	for _, bad := range []string{
		"",
		"other-model/secret.tar.gz",
		"backups-other/secret.tar.gz",
		"backups/../other/secret.tar.gz",
		"../secret.tar.gz",
	} {
		_, err := s.download(bad)
		assert.NotNil(t, err)
	}
}
