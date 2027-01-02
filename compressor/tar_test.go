package compressor

import (
	"os"
	"path/filepath"
	"strings"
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
	// Extra args are separate arguments placed before `-cf`, which takes the
	// archive file name as its argument.
	if helper.IsGnuTar {
		assert.Equal(t, opts, []string{"--ignore-failed-read", "-a", "--foo", "--bar", "--dar", "-cf"})
	} else {
		assert.Equal(t, opts, []string{"-a", "--foo", "--bar", "--dar", "-cf"})
	}
}

func TestRun_TarArgs(t *testing.T) {
	if _, err := helper.Exec("tar", "--version"); err != nil {
		t.Skip("tar is required for this test")
	}

	tempRoot := t.TempDir()
	modelName := "repro"
	tempPath := filepath.Join(tempRoot, "workdir")
	dumpPath := filepath.Join(tempPath, modelName)
	assert.Nil(t, os.MkdirAll(dumpPath, 0o755))
	assert.Nil(t, os.WriteFile(filepath.Join(dumpPath, "keep.txt"), []byte("keep\n"), 0o644))
	assert.Nil(t, os.WriteFile(filepath.Join(dumpPath, "skip.log"), []byte("skip\n"), 0o644))

	v := viper.New()
	v.SetDefault("filename_format", "2006.01.02.15.04.05")
	v.Set("args", "--exclude=*.log")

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

	out, err := helper.Exec("tar", "-tf", archivePath)
	assert.Nil(t, err)
	assert.True(t, strings.Contains(out, "keep.txt"))
	assert.False(t, strings.Contains(out, "skip.log"))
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
