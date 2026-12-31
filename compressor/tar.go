package compressor

import (
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/gobackup/gobackup/helper"
)

type Tar struct {
	Base
}

func (tar *Tar) perform() (archivePath string, err error) {
	filePath := tar.archiveFilePath(tar.ext)

	opts := tar.options()
	opts = append(opts, filePath)
	// -C scopes the archive root to TempPath without changing process cwd.
	opts = append(opts, "-C", filepath.Dir(tar.model.DumpPath), tar.name)
	archivePath = filePath

	_, err = helper.Exec("tar", opts...)

	return
}

func (tar *Tar) options() (opts []string) {
	if helper.IsGnuTar {
		opts = append(opts, "--ignore-failed-read")
	}

	var useCompressProgram bool
	if len(tar.parallelProgram) > 0 {
		if path, err := exec.LookPath(tar.parallelProgram); err == nil {
			useCompressProgram = true
			opts = append(opts, "--use-compress-program", path)
		}
	}
	if !useCompressProgram {
		opts = append(opts, "-a")
	}

	// Extra args must come before `-cf`, because `-cf` takes the archive file
	// name as its argument. Split them so that multiple flags are separate args.
	opts = append(opts, strings.Fields(tar.viper.GetString("args"))...)
	opts = append(opts, "-cf")

	return
}
