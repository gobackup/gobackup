package storage

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/longbridgeapp/assert"
	"github.com/spf13/viper"
)

const testStateKey = ".gobackup-state/db.json"

// fakeBucket is a small S3 server. `fail` may return a status code to refuse a request.
type fakeBucket struct {
	t     *testing.T
	url   string
	files map[string]string
	fail  func(method, key string) int
}

func newFakeBucket(t *testing.T) *fakeBucket {
	b := &fakeBucket{t: t, files: map[string]string{}}
	srv := httptest.NewServer(b)
	t.Cleanup(srv.Close)
	b.url = srv.URL
	return b
}

func (b *fakeBucket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(r.URL.Path, "/b/")
	if b.fail != nil {
		if status := b.fail(r.Method, key); status != 0 {
			w.WriteHeader(status)
			return
		}
	}

	switch r.Method {
	case http.MethodPut:
		body, _ := io.ReadAll(r.Body)
		b.files[key] = string(body)
	case http.MethodDelete:
		delete(b.files, key)
		w.WriteHeader(http.StatusNoContent)
	case http.MethodGet:
		body, ok := b.files[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(body))
	}
}

// backups returns what is left in the bucket, without the state file.
func (b *fakeBucket) backups() string {
	keys := []string{}
	for key := range b.files {
		if key != testStateKey {
			keys = append(keys, strings.TrimSuffix(key, ".tar"))
		}
	}
	sort.Strings(keys)
	return strings.Join(keys, " ")
}

// backup uploads one backup and runs the cycler, as runModel does. With parts it is a split backup.
func (b *fakeBucket) backup(key string, keep int, parts ...string) {
	b.t.Helper()

	dir := b.t.TempDir()
	base := Base{archivePath: filepath.Join(dir, key), viper: viper.New()}
	files := []string{key}
	if len(parts) != 0 {
		files = nil
		for _, part := range parts {
			files = append(files, filepath.Join(key, part))
		}
		base.fileKeys = files
	}
	for _, file := range files {
		assert.NoError(b.t, os.MkdirAll(filepath.Dir(filepath.Join(dir, file)), 0755))
		assert.NoError(b.t, os.WriteFile(filepath.Join(dir, file), []byte("backup"), 0600))
	}

	base.viper.Set("endpoint", b.url)
	base.viper.Set("bucket", "b")
	base.viper.Set("access_key_id", "x")
	base.viper.Set("secret_access_key", "x")
	base.viper.Set("max_retries", 0)

	s := &S3{Base: base, Service: "s3"}
	assert.NoError(b.t, s.open())
	assert.NoError(b.t, s.upload(key))

	cycler := &Cycler{name: "db"}
	cycler.run(s, key, base.fileKeys, keep, s.delete)
}

// newContainer drops the local state, and returns the path so a test can go back to it.
func newContainer(t *testing.T) string {
	original := cyclerPath
	t.Cleanup(func() { cyclerPath = original })
	cyclerPath = filepath.Join(t.TempDir(), "cycler")
	return cyclerPath
}

func day(n int) string {
	return fmt.Sprintf("%02d.tar", n)
}

func TestCycler_retry_failed_delete(t *testing.T) {
	for _, container := range []bool{false, true} {
		t.Run(fmt.Sprintf("container=%v", container), func(t *testing.T) {
			b := newFakeBucket(t)
			newContainer(t)

			for n := 1; n <= 10; n++ {
				if container {
					newContainer(t)
				}
				b.fail = func(method, key string) int {
					if method == http.MethodDelete && (n == 5 || n == 6) {
						return http.StatusForbidden
					}
					return 0
				}
				b.backup(day(n), 3)
				if n == 6 {
					assert.Equal(t, "02 03 04 05 06", b.backups())
				}
			}
			assert.Equal(t, "08 09 10", b.backups())
		})
	}
}

func TestCycler_retry_failed_delete_of_one_part(t *testing.T) {
	b := newFakeBucket(t)
	newContainer(t)

	b.backup("01", 1, "a", "b")
	b.fail = func(method, key string) int {
		if method == http.MethodDelete && key == "01/b" {
			return http.StatusInternalServerError
		}
		return 0
	}
	b.backup("02", 1, "a", "b")
	assert.Equal(t, "01/b 02/a 02/b", b.backups())

	b.fail = nil
	b.backup("03", 1, "a", "b")
	assert.Equal(t, "03/a 03/b", b.backups())
}

func TestCycler_failed_directory_delete_is_not_retried(t *testing.T) {
	newContainer(t)
	cycler := Cycler{packages: PackageList{{FileKey: "01", FileKeys: []string{"01/a"}}}}
	cycler.run(nil, "02", nil, 1, func(fileKey string) error {
		if fileKey == "01/" {
			return fmt.Errorf("directory not empty")
		}
		return nil
	})

	assert.Equal(t, 1, len(cycler.packages))
	assert.Equal(t, "02", cycler.packages[0].FileKey)
}

// A failed delete must not use up a place among the `keep` newest backups.
func TestCycler_failed_delete_with_changed_keep(t *testing.T) {
	for keep, want := range map[int]string{0: "01 02 03 04 05", 2: "04 05", 3: "03 04 05", 4: "02 03 04 05", 9: "01 02 03 04 05"} {
		t.Run(fmt.Sprintf("keep=%d", keep), func(t *testing.T) {
			b := newFakeBucket(t)
			newContainer(t)
			b.fail = func(method, key string) int {
				if method == http.MethodDelete {
					return http.StatusForbidden
				}
				return 0
			}
			for n := 1; n <= 4; n++ {
				b.backup(day(n), 3)
			}

			b.fail = nil
			b.backup(day(5), keep)
			assert.Equal(t, want, b.backups())
		})
	}
}

// With a `filename_format` that repeats, an old entry can have the name of a newer backup.
func TestCycler_never_deletes_a_reused_name(t *testing.T) {
	b := newFakeBucket(t)
	newContainer(t)
	b.backup("mon.tar", 2)
	b.backup("tue.tar", 2)
	b.fail = func(method, key string) int {
		if method == http.MethodDelete {
			return http.StatusForbidden
		}
		return 0
	}
	b.backup("wed.tar", 2)

	b.fail = nil
	b.backup("mon.tar", 2)
	assert.Equal(t, "mon wed", b.backups())
}
