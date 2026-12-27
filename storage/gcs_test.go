package storage

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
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

	"github.com/gobackup/gobackup/config"
)

// fakeGCS stands in for all Google hosts, so that the real client can log in, upload, delete and sign URLs.
type fakeGCS struct {
	t           *testing.T
	credentials string
	key         *rsa.PublicKey
	files       map[string]string
	// fail may return a status code to refuse a request.
	fail func(method, key string) int
	// loseReply answers the next upload with a 503, although it is stored.
	loseReply bool
	uploads   int
	deletes   int
	// readErrors are the answers to the next reads.
	readErrors []int
	path       string
}

func newFakeGCS(t *testing.T) *fakeGCS {
	t.Helper()
	g := &fakeGCS{t: t, files: map[string]string{}, path: "backups"}
	srv := httptest.NewTLSServer(g)
	t.Cleanup(srv.Close)

	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
		},
		TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "example.com"},
	}
	t.Setenv("STORAGE_EMULATOR_HOST", "")
	originalDelays := stateRetryDelays
	t.Cleanup(func() { stateRetryDelays = originalDelays })
	stateRetryDelays = []time.Duration{0, 0}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	assert.NoError(t, err)
	credentials, err := json.Marshal(map[string]string{
		"type":         "service_account",
		"client_email": "test@example.com",
		"token_uri":    "https://oauth2.googleapis.com/token",
		"private_key": string(pem.EncodeToMemory(&pem.Block{
			Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key),
		})),
	})
	assert.NoError(t, err)
	g.credentials, g.key = string(credentials), &key.PublicKey
	return g
}

func (g *fakeGCS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/token" {
		_, _ = io.WriteString(w, `{"access_token": "x", "token_type": "Bearer", "expires_in": 3600}`)
		return
	}

	key, content := "", ""
	switch r.Method {
	case http.MethodPost:
		key, content = g.readUpload(r)
		g.uploads++
	case http.MethodDelete:
		key = strings.TrimPrefix(r.URL.Path, "/storage/v1/b/b/o/")
		g.deletes++
	case http.MethodGet: // by the client, or a signed URL
		key = strings.TrimPrefix(r.URL.Path, "/b/")
		if r.Header.Get("Authorization") != "Bearer x" && !g.isSigned(r) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if len(g.readErrors) != 0 {
			w.WriteHeader(g.readErrors[0])
			g.readErrors = g.readErrors[1:]
			return
		}
	}
	if g.fail != nil {
		if status := g.fail(r.Method, key); status != 0 {
			w.WriteHeader(status)
			return
		}
	}

	stored, exists := g.files[key]
	switch {
	case r.Method == http.MethodPost && exists && r.URL.Query().Get("ifGenerationMatch") == "0":
		w.WriteHeader(http.StatusPreconditionFailed)
	case r.Method == http.MethodPost:
		g.files[key] = content
		if g.loseReply {
			g.loseReply = false
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"bucket": "b", "name": key})
	case !exists:
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodDelete:
		delete(g.files, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		_, _ = io.WriteString(w, stored)
	}
}

// isSigned checks a signature of version 2: https://cloud.google.com/storage/docs/access-control/signed-urls-v2
func (g *fakeGCS) isSigned(r *http.Request) bool {
	query := r.URL.Query()
	signature, err := base64.StdEncoding.DecodeString(query.Get("Signature"))
	if err != nil {
		return false
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\n\n\n%s\n%s", r.Method, query.Get("Expires"), r.URL.EscapedPath())))
	return rsa.VerifyPKCS1v15(g.key, crypto.SHA256, sum[:], signature) == nil
}

// readUpload returns the name and the content of an upload: JSON metadata, then the data.
func (g *fakeGCS) readUpload(r *http.Request) (string, string) {
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	assert.NoError(g.t, err)
	parts := multipart.NewReader(r.Body, params["boundary"])

	var object struct{ Name string }
	part, err := parts.NextPart()
	assert.NoError(g.t, err)
	assert.NoError(g.t, json.NewDecoder(part).Decode(&object))

	part, err = parts.NextPart()
	assert.NoError(g.t, err)
	content, err := io.ReadAll(part)
	assert.NoError(g.t, err)
	return object.Name, string(content)
}

func (g *fakeGCS) config() *viper.Viper {
	v := viper.New()
	v.Set("bucket", "b")
	v.Set("path", g.path)
	v.Set("credentials", g.credentials)
	return v
}

// run does the whole storage step for a backup with the given files, or for a plain file.
func (g *fakeGCS) run(name, content string, keep int, files ...string) error {
	g.t.Helper()
	archivePath := filepath.Join(g.t.TempDir(), name)
	paths := []string{archivePath}
	if len(files) != 0 {
		paths = nil
		for _, file := range files {
			paths = append(paths, filepath.Join(archivePath, file))
		}
	}
	for _, file := range paths {
		assert.NoError(g.t, os.MkdirAll(filepath.Dir(file), 0755))
		assert.NoError(g.t, os.WriteFile(file, []byte(content), 0600))
	}

	v := g.config()
	v.Set("keep", keep)
	return runModel(config.ModelConfig{Name: "db"}, archivePath, config.SubConfig{Type: "gcs", Viper: v})
}

// backups returns the names in the bucket, without the state file.
func (g *fakeGCS) backups() string {
	names := []string{}
	for key := range g.files {
		if key != "backups/"+testStateKey {
			names = append(names, strings.TrimPrefix(key, "backups/"))
		}
	}
	sort.Strings(names)
	return strings.Join(names, " ")
}

// state returns the names in the state file.
func (g *fakeGCS) state() string {
	g.t.Helper()
	var packages PackageList
	assert.NoError(g.t, json.Unmarshal([]byte(g.files["backups/"+testStateKey]), &packages))
	names := []string{}
	for _, pkg := range packages {
		names = append(names, pkg.FileKey)
	}
	return strings.Join(names, " ")
}

func TestGCS_keep(t *testing.T) {
	for _, container := range []bool{false, true} {
		t.Run(fmt.Sprintf("container=%v", container), func(t *testing.T) {
			g := newFakeGCS(t)
			newContainer(t)

			for n, want := range []string{"01.tar", "01.tar 02.tar", "01.tar 02.tar 03.tar", "02.tar 03.tar 04.tar", "03.tar 04.tar 05.tar"} {
				if container {
					newContainer(t)
				}
				assert.NoError(t, g.run(day(n+1), "backup", 3))
				assert.Equal(t, want, g.backups())
				assert.Equal(t, want, g.state())
			}
		})
	}
}

// Earlier versions wrote the state in the bucket only once, and never read it.
func TestGCS_keep_with_outdated_state(t *testing.T) {
	for container, want := range map[bool]string{false: "04.tar 05.tar 06.tar", true: "02.tar 03.tar 04.tar 05.tar 06.tar"} {
		t.Run(fmt.Sprintf("container=%v", container), func(t *testing.T) {
			g := newFakeGCS(t)
			newContainer(t)

			assert.NoError(t, g.run(day(1), "backup", 3))
			outdated := g.files["backups/"+testStateKey]
			for n := 2; n <= 3; n++ {
				assert.NoError(t, g.run(day(n), "backup", 3))
			}
			g.files["backups/"+testStateKey] = outdated
			// They only wrote the local list to db.json
			local, err := filepath.Glob(filepath.Join(cyclerPath, "db.*.json"))
			assert.NoError(t, err)
			assert.Equal(t, 1, len(local))
			assert.NoError(t, os.Rename(local[0], filepath.Join(cyclerPath, "db.json")))

			if container {
				newContainer(t)
			}
			for n := 4; n <= 6; n++ {
				assert.NoError(t, g.run(day(n), "backup", 3))
			}
			// The backups that no list knows are left over
			assert.Equal(t, want, g.backups())
			assert.Equal(t, "04.tar 05.tar 06.tar", g.state())
		})
	}
}

func TestGCS_Download(t *testing.T) {
	g := newFakeGCS(t)
	newContainer(t)
	assert.NoError(t, g.run(day(1), "backup", 0))

	url, err := Download(config.ModelConfig{
		DefaultStorage: "gcs",
		Storages:       map[string]config.SubConfig{"gcs": {Type: "gcs", Viper: g.config()}},
	}, "backups/01.tar")
	assert.NoError(t, err)

	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	assert.NoError(t, err)
	assert.Equal(t, "backup", string(body))
}

// Without a compressor the backup has the name of the model on every run.
func TestGCS_replaces_backup_with_the_same_name(t *testing.T) {
	g := newFakeGCS(t)
	newContainer(t)

	for _, content := range []string{"first", "second"} {
		assert.NoError(t, g.run("db", content, 1, "archive.tar"))
		assert.Equal(t, "db/archive.tar", g.backups())
		assert.Equal(t, content, g.files["backups/db/archive.tar"])
	}
}

func TestGCS_upload_retry(t *testing.T) {
	g := newFakeGCS(t)
	newContainer(t)

	refused := 0
	g.fail = func(method, key string) int {
		if method == http.MethodPost && key == "backups/01.tar" && refused < 2 {
			refused++
			return http.StatusServiceUnavailable
		}
		return 0
	}
	assert.NoError(t, g.run(day(1), "backup", 0))
	assert.Equal(t, "backup", g.files["backups/01.tar"])
	assert.Equal(t, 4, g.uploads) // 3 for the backup, 1 for the state

	// The next try finds the object of the one before
	g.loseReply = true
	assert.NoError(t, g.run(day(2), "backup", 0))
	assert.Equal(t, "01.tar 02.tar", g.backups())

	// Not worth a retry
	g.uploads = 0
	g.fail = func(method, key string) int { return http.StatusForbidden }
	assert.NotNil(t, g.run(day(3), "backup", 0))
	assert.Equal(t, 1, g.uploads)
}
