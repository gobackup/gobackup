package storage

import (
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/longbridgeapp/assert"
)

// days backs up days first to last with `keep: 3`, and returns the backups left in the path.
func (g *fakeGCS) days(first, last int, container bool) string {
	g.t.Helper()
	for n := first; n <= last; n++ {
		if container {
			newContainer(g.t)
		}
		assert.NoError(g.t, g.run(fmt.Sprintf("%02d", n), "backup", 3))
	}

	keys := []string{}
	for key := range g.files {
		if path.Dir(key) == g.path {
			keys = append(keys, path.Base(key))
		}
	}
	sort.Strings(keys)
	return strings.Join(keys, " ")
}

func TestGCS_cycler(t *testing.T) {
	for _, storagePath := range []string{"backups", "back ups?/db"} {
		for _, container := range []bool{true, false} {
			t.Run(fmt.Sprintf("path=%q container=%v", storagePath, container), func(t *testing.T) {
				g := newFakeGCS(t)
				newContainer(t)
				g.path = storagePath
				assert.Equal(t, "10 11 12", g.days(1, 12, container))
			})
		}
	}
}

// Like the credentials of the metadata server, these have no private key.
func TestGCS_cycler_without_private_key(t *testing.T) {
	g := newFakeGCS(t)
	g.credentials = `{"type": "authorized_user", "client_id": "x", "client_secret": "x", "refresh_token": "x"}`
	t.Setenv("GCE_METADATA_HOST", "127.0.0.1:1")
	assert.Equal(t, "10 11 12", g.days(1, 12, true))
}

func TestGCS_cycler_unreadable_state(t *testing.T) {
	down := http.StatusServiceUnavailable
	cases := []struct {
		name       string
		container  bool
		readErrors []int
		want       string
	}{
		{"container, a retry works", true, []int{down, down}, "10 11 12"},
		// Nothing remembers 07, but the older ones are not forgotten
		{"container, one run fails", true, []int{down, down, down}, "07 10 11 12"},
		{"host, one run fails", false, []int{down, down, down}, "10 11 12"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := newFakeGCS(t)
			newContainer(t)
			g.days(1, 6, c.container)
			g.readErrors = c.readErrors
			assert.Equal(t, c.want, g.days(7, 12, c.container))
			assert.Equal(t, 0, len(g.readErrors))
		})
	}
}

// Without permission to list, GCS answers 403 for a state that does not exist yet.
func TestGCS_cycler_forbidden_state_is_created(t *testing.T) {
	g := newFakeGCS(t)
	newContainer(t)
	g.readErrors = []int{http.StatusForbidden}
	assert.Equal(t, "03 04 05", g.days(1, 5, true))
}

func TestGCS_cycler_forbidden_state_is_not_replaced(t *testing.T) {
	g := newFakeGCS(t)
	newContainer(t)
	g.days(1, 3, true)
	g.readErrors = []int{http.StatusForbidden}
	// Nothing remembers 04, but the older ones are not forgotten
	assert.Equal(t, "04 07 08 09", g.days(4, 9, true))
}

// Credentials that can never read the state use the local one.
func TestGCS_cycler_without_permission_to_read(t *testing.T) {
	g := newFakeGCS(t)
	newContainer(t)
	g.days(1, 1, false)
	g.readErrors = slices.Repeat([]int{http.StatusForbidden}, 11)
	assert.Equal(t, "09 10 11", g.days(2, 11, false))
	g.deletes = 0
	assert.Equal(t, "10 11 12", g.days(12, 12, false))
	assert.Equal(t, 1, g.deletes)
	assert.Equal(t, 0, len(g.readErrors))

	// The permission is added later
	assert.Equal(t, "12 13 14", g.days(13, 14, false))
}

// The local state is outdated, because other hosts or containers ran since.
func TestGCS_cycler_unreadable_state_with_outdated_local_state(t *testing.T) {
	g := newFakeGCS(t)
	newContainer(t)
	g.days(1, 3, false)
	host := cyclerPath
	g.days(4, 6, true)

	cyclerPath = host
	g.readErrors = []int{503, 503, 503}
	g.days(7, 7, false)
	assert.Equal(t, "08 09 10", g.days(8, 10, false))
}

// Earlier versions wrote the state once and could never replace it, only db.json was updated.
func TestGCS_cycler_state_of_earlier_version(t *testing.T) {
	for _, outage := range []bool{false, true} {
		t.Run(fmt.Sprintf("outage=%v", outage), func(t *testing.T) {
			g := newFakeGCS(t)
			newContainer(t)
			g.days(1, 1, false)
			stateKey := g.path + "/" + testStateKey
			firstState := g.files[stateKey]
			g.days(2, 6, false)
			lastState := g.files[stateKey]

			g.files[stateKey] = firstState
			cyclerPath = t.TempDir()
			assert.NoError(t, os.WriteFile(filepath.Join(cyclerPath, "db.json"), []byte(lastState), 0600))
			if outage {
				g.readErrors = []int{503, 503, 503}
			}
			g.days(7, 7, false)
			assert.Equal(t, "06 07 08", g.days(8, 8, false))
			assert.Equal(t, "10 11 12", g.days(9, 12, true))
		})
	}
}

// db.json does not say which path it is for, so it must not count in a path that is used later.
func TestGCS_cycler_path_changed_after_upgrade(t *testing.T) {
	g := newFakeGCS(t)
	newContainer(t)
	g.path = "new"
	g.days(1, 3, true)

	g.path = "old"
	cyclerPath = t.TempDir()
	g.days(4, 6, false)
	files, err := filepath.Glob(filepath.Join(cyclerPath, "db.*.json"))
	assert.NoError(t, err)
	assert.Equal(t, 1, len(files))
	assert.NoError(t, os.Rename(files[0], filepath.Join(cyclerPath, "db.json")))
	g.days(7, 7, false)

	g.path = "new"
	assert.Equal(t, "02 03 08", g.days(8, 8, false))
}

func TestGCS_cycler_path_with_question_mark(t *testing.T) {
	g := newFakeGCS(t)
	newContainer(t)
	for _, p := range []string{"a?1", "a?2"} {
		g.path = p
		g.days(1, 1, false)
	}
	files, err := filepath.Glob(filepath.Join(cyclerPath, "db.*.json"))
	assert.NoError(t, err)
	assert.Equal(t, 2, len(files))
}

func TestCycler_hasLocalFile(t *testing.T) {
	name := filepath.Join(t.TempDir(), "db[1].json")
	assert.False(t, hasLocalFile(name))
	for _, file := range []string{name, strings.Replace(name, ".json", ".other.json", 1)} {
		assert.NoError(t, os.WriteFile(file, []byte("[]"), 0600))
	}
	assert.False(t, hasLocalFile(name))
	assert.NoError(t, os.WriteFile(localFileFor(name, "gs://b/db.json"), []byte("[]"), 0600))
	assert.True(t, hasLocalFile(name))
}
