package model

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gobackup/gobackup/config"
	"github.com/gobackup/gobackup/helper"
	"github.com/longbridgeapp/assert"
)

// A model that finishes first must not remove the dump files of one that is still running.
func TestPerformWhileAnotherModelIsRunning(t *testing.T) {
	dir := t.TempDir()
	started := filepath.Join(dir, "started")
	rdb := filepath.Join(dir, "dump.rdb")
	assert.NoError(t, os.WriteFile(rdb, []byte("REDIS"), 0600))

	configFile := filepath.Join(dir, "gobackup.yml")
	assert.NoError(t, os.WriteFile(configFile, []byte(fmt.Sprintf(`
models:
  perform_slow:
    databases:
      cache:
        type: redis
        mode: copy
        rdb_path: %[1]s
        after_script: touch %[2]s && sleep 2
    storages:
      local:
        type: local
        path: %[3]s/slow
  perform_quick:
    databases:
      cache:
        type: redis
        mode: copy
        rdb_path: %[1]s
    storages:
      local:
        type: local
        path: %[3]s/quick
`, rdb, started, dir)), 0600))
	assert.NoError(t, config.Init(configFile))

	slow := make(chan error, 1)
	go func() {
		slow <- GetModelByName("perform_slow").Perform()
	}()

	for i := 0; i < 100 && !helper.IsExistsPath(started); i++ {
		time.Sleep(50 * time.Millisecond)
	}
	assert.True(t, helper.IsExistsPath(started))

	assert.NoError(t, GetModelByName("perform_quick").Perform())
	assert.NoError(t, <-slow)

	for _, name := range []string{"slow", "quick"} {
		archives, err := filepath.Glob(filepath.Join(dir, name, "*.tar"))
		assert.NoError(t, err)
		assert.Equal(t, 1, len(archives))

		out, err := helper.Exec("tar", "-tf", archives[0])
		assert.NoError(t, err)
		assert.Contains(t, out, "perform_"+name+"/redis/cache/dump.rdb")
	}
}
