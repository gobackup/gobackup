package database

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/longbridgeapp/assert"
	"github.com/spf13/viper"

	"github.com/gobackup/gobackup/config"
)

// The database is an etcd with a fake `etcdctl` in PATH, because its dump is only one command.
func Test_runModel_onExit(t *testing.T) {
	tests := []struct {
		onExit       string
		afterSuccess bool
		afterFailure bool
	}{
		{onExit: "", afterSuccess: true, afterFailure: false},
		{onExit: "always", afterSuccess: true, afterFailure: true},
		{onExit: "success", afterSuccess: true, afterFailure: false},
		{onExit: "failure", afterSuccess: false, afterFailure: true},
		{onExit: "unknown", afterSuccess: true, afterFailure: false},
	}

	for _, tt := range tests {
		for _, dump := range []struct {
			name   string
			script string
			after  bool
		}{
			{name: "dump succeeded", script: "exit 0", after: tt.afterSuccess},
			{name: "dump failed", script: "echo dump error >&2; exit 1", after: tt.afterFailure},
		} {
			t.Run("on_exit="+tt.onExit+" "+dump.name, func(t *testing.T) {
				dir := t.TempDir()
				assert.NoError(t, os.WriteFile(filepath.Join(dir, "etcdctl"), []byte("#!/bin/sh\n"+dump.script+"\n"), 0700))
				t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

				marker := filepath.Join(dir, "after_script_ran")
				v := viper.New()
				v.Set("endpoint", "localhost:2379")
				v.Set("after_script", "touch '"+marker+"'")
				if tt.onExit != "" {
					v.Set("on_exit", tt.onExit)
				}

				err := runModel(
					config.ModelConfig{DumpPath: filepath.Join(dir, "dump")},
					config.SubConfig{Type: "etcd", Name: "etcd1", Viper: v},
				)
				if dump.name == "dump succeeded" {
					assert.NoError(t, err)
				} else {
					// after_script does not hide the error of the dump
					assert.EqualError(t, err, "dump error\n")
				}

				_, statErr := os.Stat(marker)
				assert.Equal(t, dump.after, statErr == nil)
			})
		}
	}
}
