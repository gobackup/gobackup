package database

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gobackup/gobackup/config"
	"github.com/longbridgeapp/assert"
	"github.com/spf13/viper"
)

const vaultTestToken = "test-token"

// vaultSnapshot builds an archive with the same layout as a Vault raft snapshot.
func vaultSnapshot(t *testing.T, names ...string) []byte {
	t.Helper()

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, name := range names {
		content := []byte("content of " + name)
		assert.NoError(t, tw.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(content))}))
		_, err := tw.Write(content)
		assert.NoError(t, err)
	}
	assert.NoError(t, tw.Close())
	assert.NoError(t, gz.Close())
	return buf.Bytes()
}

func completeVaultSnapshot(t *testing.T) []byte {
	return vaultSnapshot(t, "meta.json", "state.bin", "SHA256SUMS", "SHA256SUMS.sealed")
}

// vaultHandler behaves like the snapshot API of an active Vault node.
func vaultHandler(snapshot []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/sys/storage/raft/snapshot" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Vault-Token") != vaultTestToken {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"errors":["2 errors occurred:\n\t* permission denied\n\t* invalid token\n\n"]}`))
			return
		}
		_, _ = w.Write(snapshot)
	}
}

func newVaultConfig(t *testing.T, settings map[string]any) (config.ModelConfig, config.SubConfig) {
	t.Helper()

	v := viper.New()
	for key, value := range settings {
		v.Set(key, value)
	}
	return config.ModelConfig{DumpPath: t.TempDir()}, config.SubConfig{Type: "vault", Name: "vault1", Viper: v}
}

// runVault runs a backup and returns the path where the snapshot is expected.
func runVault(t *testing.T, settings map[string]any) (string, error) {
	t.Helper()

	model, dbConfig := newVaultConfig(t, settings)
	return filepath.Join(model.DumpPath, "vault", "vault1", "vault.snap"), runModel(model, dbConfig)
}

func assertVaultFailed(t *testing.T, snapshotPath string, err error, message string) {
	t.Helper()

	if err == nil {
		t.Fatalf("expected an error that contains %q", message)
	}
	if !strings.Contains(err.Error(), message) {
		t.Errorf("expected error %q to contain %q", err, message)
	}
	if strings.Contains(err.Error(), vaultTestToken) {
		t.Errorf("error contains the token: %q", err)
	}
	if _, statErr := os.Stat(snapshotPath); !os.IsNotExist(statErr) {
		t.Errorf("expected no snapshot file to be left, got %v", statErr)
	}
}

func TestVault_init(t *testing.T) {
	cases := []struct {
		name     string
		settings map[string]any
		message  string
	}{
		{"no endpoint", map[string]any{"token": "t"}, "endpoint"},
		{"endpoint without scheme", map[string]any{"endpoint": "127.0.0.1:8200", "token": "t"}, "endpoint"},
		{"endpoint with other scheme", map[string]any{"endpoint": "ftp://127.0.0.1", "token": "t"}, "endpoint"},
		{"no token", map[string]any{"endpoint": "http://127.0.0.1:8200"}, "token"},
		{"token and token_file", map[string]any{"endpoint": "http://127.0.0.1:8200", "token": "t", "token_file": "f"}, "mutually exclusive"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			model, dbConfig := newVaultConfig(t, tc.settings)
			db := &Vault{Base: newBase(model, dbConfig)}
			err := db.init()
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Errorf("expected an error that contains %q, got %v", tc.message, err)
			}
		})
	}
}

func TestVault_perform(t *testing.T) {
	snapshot := completeVaultSnapshot(t)
	server := httptest.NewServer(vaultHandler(snapshot))
	defer server.Close()

	tokenFile := filepath.Join(t.TempDir(), "token")
	assert.NoError(t, os.WriteFile(tokenFile, []byte(vaultTestToken+"\n"), 0600))

	for name, settings := range map[string]map[string]any{
		"token":          {"endpoint": server.URL, "token": vaultTestToken},
		"token_file":     {"endpoint": server.URL, "token_file": tokenFile},
		"trailing slash": {"endpoint": server.URL + "/", "token": vaultTestToken},
	} {
		t.Run(name, func(t *testing.T) {
			snapshotPath, err := runVault(t, settings)
			assert.NoError(t, err)

			saved, err := os.ReadFile(snapshotPath)
			assert.NoError(t, err)
			assert.True(t, bytes.Equal(snapshot, saved))

			info, err := os.Stat(snapshotPath)
			assert.NoError(t, err)
			assert.Equal(t, os.FileMode(0600), info.Mode().Perm())
		})
	}
}

func TestVault_perform_errorResponse(t *testing.T) {
	server := httptest.NewServer(vaultHandler(nil))
	defer server.Close()

	snapshotPath, err := runVault(t, map[string]any{"endpoint": server.URL, "token": "wrong"})
	assertVaultFailed(t, snapshotPath, err, "403 Forbidden: 2 errors occurred: * permission denied * invalid token")
}

func TestVault_perform_missingTokenFile(t *testing.T) {
	snapshotPath, err := runVault(t, map[string]any{
		"endpoint":   "http://127.0.0.1:8200",
		"token_file": filepath.Join(t.TempDir(), "missing"),
	})
	assertVaultFailed(t, snapshotPath, err, "token_file")
}

func TestVault_perform_incompleteSnapshot(t *testing.T) {
	complete := completeVaultSnapshot(t)

	for name, body := range map[string][]byte{
		"empty":        {},
		"not gzip":     []byte("<html>login</html>"),
		"truncated":    complete[:len(complete)-20],
		"no seal file": vaultSnapshot(t, "meta.json", "state.bin", "SHA256SUMS"),
	} {
		t.Run(name, func(t *testing.T) {
			// The response itself ends normally, only its content is incomplete.
			server := httptest.NewServer(vaultHandler(body))
			defer server.Close()

			snapshotPath, err := runVault(t, map[string]any{"endpoint": server.URL, "token": vaultTestToken})
			assertVaultFailed(t, snapshotPath, err, "incomplete snapshot")
		})
	}
}

func TestVault_perform_connectionCut(t *testing.T) {
	snapshot := completeVaultSnapshot(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(snapshot[:len(snapshot)/2])
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}))
	defer server.Close()

	snapshotPath, err := runVault(t, map[string]any{"endpoint": server.URL, "token": vaultTestToken})
	assertVaultFailed(t, snapshotPath, err, "unexpected EOF")
}

func TestVault_perform_timeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()

	snapshotPath, err := runVault(t, map[string]any{"endpoint": server.URL, "token": vaultTestToken, "timeout": 1})
	assertVaultFailed(t, snapshotPath, err, "Client.Timeout")
}

func TestVault_perform_redirectToLeader(t *testing.T) {
	leader := httptest.NewServer(vaultHandler(completeVaultSnapshot(t)))
	defer leader.Close()

	redirect := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, leader.URL+r.URL.Path, http.StatusTemporaryRedirect)
	})
	standby := httptest.NewServer(redirect)
	defer standby.Close()
	tlsStandby := httptest.NewTLSServer(redirect)
	defer tlsStandby.Close()

	_, err := runVault(t, map[string]any{"endpoint": standby.URL, "token": vaultTestToken})
	assert.NoError(t, err)

	// The token must not be sent in clear text after a redirect.
	snapshotPath, err := runVault(t, map[string]any{"endpoint": tlsStandby.URL, "token": vaultTestToken, "skip_verify": true})
	assertVaultFailed(t, snapshotPath, err, "redirect from https to http")
}

func TestVault_perform_tls(t *testing.T) {
	server := httptest.NewTLSServer(vaultHandler(completeVaultSnapshot(t)))
	defer server.Close()

	caCert := filepath.Join(t.TempDir(), "ca.pem")
	assert.NoError(t, os.WriteFile(caCert, pem.EncodeToMemory(&pem.Block{
		Type:  "CERTIFICATE",
		Bytes: server.Certificate().Raw,
	}), 0600))

	_, err := runVault(t, map[string]any{"endpoint": server.URL, "token": vaultTestToken, "ca_cert": caCert})
	assert.NoError(t, err)

	_, err = runVault(t, map[string]any{"endpoint": server.URL, "token": vaultTestToken, "skip_verify": true})
	assert.NoError(t, err)

	snapshotPath, err := runVault(t, map[string]any{"endpoint": server.URL, "token": vaultTestToken})
	assertVaultFailed(t, snapshotPath, err, "certificate")

	notACert := filepath.Join(t.TempDir(), "empty.pem")
	assert.NoError(t, os.WriteFile(notACert, nil, 0600))
	snapshotPath, err = runVault(t, map[string]any{"endpoint": server.URL, "token": vaultTestToken, "ca_cert": notACert})
	assertVaultFailed(t, snapshotPath, err, "ca_cert")
}
