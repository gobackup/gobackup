package model

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gobackup/gobackup/config"
	"github.com/longbridgeapp/assert"
	"github.com/spf13/viper"
)

func testModel(t *testing.T) (Model, string) {
	t.Helper()

	source := filepath.Join(t.TempDir(), "data.txt")
	assert.NoError(t, os.WriteFile(source, []byte("hello"), 0600))

	archive := viper.New()
	archive.Set("includes", []string{source})

	target := t.TempDir()
	storage := viper.New()
	storage.Set("path", target)

	compress := viper.New()
	compress.Set("filename_format", "2006.01.02.15.04.05")

	tempPath := t.TempDir()

	return Model{Config: config.ModelConfig{
		Name:         "demo",
		TempPath:     tempPath,
		DumpPath:     filepath.Join(tempPath, "demo"),
		CompressWith: config.SubConfig{Type: "tar", Viper: compress},
		Archive:      archive,
		Storages:     map[string]config.SubConfig{"disk": {Name: "disk", Type: "local", Viper: storage}},
		Viper:        viper.New(),
	}}, target
}

func assertNothingStored(t *testing.T, target string) {
	t.Helper()

	entries, err := os.ReadDir(target)
	assert.NoError(t, err)
	assert.Equal(t, 0, len(entries))
}

func TestModel_Perform_unsupportedDatabaseType(t *testing.T) {
	m, target := testModel(t)
	m.Config.Databases = map[string]config.SubConfig{"app": {Name: "app", Type: "postgres", Viper: viper.New()}}

	assert.EqualError(t, m.Perform(), `model: demo databases.app has unsupported type: "postgres"`)
	assertNothingStored(t, target)
}

func TestModel_Perform_unsupportedEncryptType(t *testing.T) {
	m, target := testModel(t)
	m.Config.EncryptWith = config.SubConfig{Type: "gpg", Viper: viper.New()}

	assert.EqualError(t, m.Perform(), "Unsupported encrypt type: gpg")
	assertNothingStored(t, target)
}

func TestModel_Perform_unsupportedStorageType(t *testing.T) {
	m, target := testModel(t)
	m.Config.Storages["disk"] = config.SubConfig{Name: "disk", Type: "dropbox", Viper: viper.New()}

	assert.EqualError(t, m.Perform(), `model: demo storages.disk has unsupported type: "dropbox"`)
	assertNothingStored(t, target)
}

func TestModel_Perform_panicIsAFailure(t *testing.T) {
	m, _ := testModel(t)
	// A storage without its config makes open() panic.
	m.Config.Storages["disk"] = config.SubConfig{Name: "disk", Type: "local"}

	assert.Error(t, m.Perform())
}
