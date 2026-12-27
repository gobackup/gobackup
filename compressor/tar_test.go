package compressor

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gobackup/gobackup/config"
	"github.com/gobackup/gobackup/helper"
	"github.com/longbridgeapp/assert"
	"github.com/spf13/viper"
)

func TestTar_options(t *testing.T) {
	viper := viper.New()
	viper.Set("args", "--foo --bar --dar")
	base := newBase(config.ModelConfig{
		CompressWith: config.SubConfig{
			Type:  "compress_with",
			Name:  "tar",
			Viper: viper,
		},
	},
	)

	tar := &Tar{base}
	opts := tar.options()
	if helper.IsGnuTar {
		assert.Equal(t, opts[0], "--ignore-failed-read")
		assert.Equal(t, opts[1], "-a")
		assert.Equal(t, opts[2], "-cf")
	} else {
		assert.Equal(t, opts[0], "-a")
		assert.Equal(t, opts[1], "-cf")
		assert.Equal(t, opts[2], "--foo --bar --dar")
	}

}

// Regression for #407: compression must not change the process working directory.
func TestRun_PreservesWorkingDirectory(t *testing.T) {
	if _, err := helper.Exec("tar", "--version"); err != nil {
		t.Skip("tar is required for this test")
	}

	cwdBefore, err := os.Getwd()
	assert.Nil(t, err)

	tempRoot := t.TempDir()
	modelName := "repro"
	tempPath := filepath.Join(tempRoot, "workdir")
	dumpPath := filepath.Join(tempPath, modelName)
	assert.Nil(t, os.MkdirAll(dumpPath, 0o755))
	assert.Nil(t, os.WriteFile(filepath.Join(dumpPath, "example.txt"), []byte("test\n"), 0o644))

	v := viper.New()
	v.SetDefault("filename_format", "2006.01.02.15.04.05")

	model := config.ModelConfig{
		Name:     modelName,
		TempPath: tempPath,
		DumpPath: dumpPath,
		CompressWith: config.SubConfig{
			Type:  "tar",
			Viper: v,
		},
		Viper: viper.New(),
	}

	archivePath, err := Run(model)
	assert.Nil(t, err)
	assert.True(t, len(archivePath) > 0)

	cwdAfter, err := os.Getwd()
	assert.Nil(t, err)
	assert.Equal(t, cwdBefore, cwdAfter)

	_, err = os.Stat(archivePath)
	assert.Nil(t, err)
}
