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
	"time"

	"github.com/longbridgeapp/assert"
	"github.com/spf13/viper"
)

// stateBucket is a small S3 server that answers the next reads with readErrors first.
type stateBucket struct {
	url        string
	files      map[string]string
	readErrors []int
}

func newStateBucket(t *testing.T) *stateBucket {
	b := &stateBucket{files: map[string]string{}}
	srv := httptest.NewServer(b)
	t.Cleanup(srv.Close)
	b.url = srv.URL

	originalPath, originalDelays := cyclerPath, stateRetryDelays
	t.Cleanup(func() { cyclerPath, stateRetryDelays = originalPath, originalDelays })
	cyclerPath = t.TempDir()
	stateRetryDelays = []time.Duration{0, 0}
	return b
}

func (b *stateBucket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(r.URL.Path, "/b/")
	switch r.Method {
	case http.MethodPut:
		body, _ := io.ReadAll(r.Body)
		b.files[key] = string(body)
	case http.MethodDelete:
		delete(b.files, key)
		w.WriteHeader(http.StatusNoContent)
	case http.MethodGet:
		if len(b.readErrors) != 0 {
			w.WriteHeader(b.readErrors[0])
			b.readErrors = b.readErrors[1:]
			return
		}
		body, ok := b.files[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(body))
	}
}

// run backs up days first to last with `keep: 3`, and returns the backups left.
func (b *stateBucket) run(t *testing.T, first, last int, container bool) string {
	t.Helper()
	for n := first; n <= last; n++ {
		if container {
			cyclerPath = t.TempDir()
		}
		key := fmt.Sprintf("%02d", n)
		dir := t.TempDir()
		assert.NoError(t, os.WriteFile(filepath.Join(dir, key), []byte("backup"), 0600))

		v := viper.New()
		v.Set("endpoint", b.url)
		v.Set("bucket", "b")
		v.Set("access_key_id", "x")
		v.Set("secret_access_key", "x")
		v.Set("max_retries", 0)
		s := &S3{Base: Base{archivePath: filepath.Join(dir, key), viper: v}, Service: "s3"}
		assert.NoError(t, s.open())
		assert.NoError(t, s.upload(key))
		(&Cycler{name: "db"}).run(s, key, nil, 3, s.delete)
	}

	keys := []string{}
	for key := range b.files {
		if !strings.HasPrefix(key, remoteStatePath) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return strings.Join(keys, " ")
}

func TestCycler_unreadable_state(t *testing.T) {
	down := http.StatusServiceUnavailable
	cases := []struct {
		name       string
		container  bool
		readErrors []int
		want       string
	}{
		{"container, a retry works", true, []int{down, down}, "08 09 10"},
		// Nothing remembers 05, but the older ones are not forgotten
		{"container, one run fails", true, []int{down, down, down}, "05 08 09 10"},
		{"host, one run fails", false, []int{down, down, down}, "08 09 10"},
		{"host, two runs fail", false, []int{down, down, down, down, down, down}, "08 09 10"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := newStateBucket(t)
			b.run(t, 1, 4, c.container)
			b.readErrors = c.readErrors
			assert.Equal(t, c.want, b.run(t, 5, 10, c.container))
			assert.Equal(t, 0, len(b.readErrors))
		})
	}
}

// The local state of a host was lost, and reads fail for two runs.
func TestCycler_unreadable_state_with_new_local_state(t *testing.T) {
	b := newStateBucket(t)
	b.run(t, 1, 4, false)

	cyclerPath = t.TempDir()
	for i := 0; i < 6; i++ {
		b.readErrors = append(b.readErrors, http.StatusInternalServerError)
	}
	assert.Equal(t, "02 03 04 05 06", b.run(t, 5, 6, false))
	assert.Equal(t, "05 06 07", b.run(t, 7, 7, false))
}

// Without permission to list, S3 answers 403 for a state that does not exist yet.
func TestCycler_forbidden_state_is_created(t *testing.T) {
	b := newStateBucket(t)
	b.readErrors = []int{http.StatusForbidden}
	assert.Equal(t, "03 04 05", b.run(t, 1, 5, true))
}
