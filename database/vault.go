package database

import (
	"archive/tar"
	"compress/gzip"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"

	"github.com/gobackup/gobackup/logger"
)

// HashiCorp Vault database, only for the integrated storage (raft)
//
// The snapshot is taken through the HTTP API, so the `vault` cli is not required
// and the token never shows up in the process list.
//
// ref:
// https://developer.hashicorp.com/vault/api-docs/system/storage/raft
//
// # keys
//
//   - type: vault
//   - endpoint: https://127.0.0.1:8200
//   - token:
//   - token_file:
//   - ca_cert:
//   - skip_verify: false
//   - timeout: 300
type Vault struct {
	Base
	endpoint      string
	token         string
	tokenFile     string
	caCert        string
	skipVerify    bool
	timeout       time.Duration
	_dumpFilePath string
}

func (db *Vault) init() (err error) {
	viper := db.viper
	viper.SetDefault("skip_verify", false)
	viper.SetDefault("timeout", 300)

	db.endpoint = strings.TrimRight(viper.GetString("endpoint"), "/")
	db.token = viper.GetString("token")
	db.tokenFile = viper.GetString("token_file")
	db.caCert = viper.GetString("ca_cert")
	db.skipVerify = viper.GetBool("skip_verify")
	db.timeout = time.Duration(viper.GetInt("timeout")) * time.Second

	if len(db.endpoint) == 0 {
		return fmt.Errorf("vault endpoint config is required")
	}
	u, err := url.Parse(db.endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || len(u.Host) == 0 {
		return fmt.Errorf("vault endpoint config must be a URL like https://127.0.0.1:8200")
	}

	if len(db.token) == 0 && len(db.tokenFile) == 0 {
		return fmt.Errorf("vault token or token_file config is required")
	}
	if len(db.token) > 0 && len(db.tokenFile) > 0 {
		return fmt.Errorf("vault `token` and `token_file` config are mutually exclusive")
	}

	db._dumpFilePath = path.Join(db.dumpPath, "vault.snap")

	return nil
}

func (db *Vault) perform() error {
	logger := logger.Tag("Vault")

	logger.Info("-> Getting raft snapshot from Vault...")

	err := db.download()
	if err == nil {
		err = verifyVaultSnapshot(db._dumpFilePath)
	}
	if err != nil {
		// Never leave a partial snapshot behind.
		os.Remove(db._dumpFilePath)
		return fmt.Errorf("vault snapshot failed: %w", err)
	}

	logger.Info("snapshot path: ", db._dumpFilePath)
	return nil
}

func (db *Vault) download() error {
	token := db.token
	if len(db.tokenFile) > 0 {
		content, err := os.ReadFile(db.tokenFile)
		if err != nil {
			return fmt.Errorf("read token_file: %w", err)
		}
		token = strings.TrimSpace(string(content))
	}

	client, err := db.httpClient()
	if err != nil {
		return err
	}

	req, err := http.NewRequest(http.MethodGet, db.endpoint+"/v1/sys/storage/raft/snapshot", nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Vault-Token", token)
	req.Header.Set("X-Vault-Request", "true")

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		var body struct {
			Errors []string `json:"errors"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&body)
		// Vault formats some errors over multiple lines, keep the log on one line.
		message := strings.Join(strings.Fields(strings.Join(body.Errors, ", ")), " ")
		return fmt.Errorf("%s: %s", resp.Status, message)
	}

	f, err := os.OpenFile(db._dumpFilePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func (db *Vault) httpClient() (*http.Client, error) {
	tlsConfig := &tls.Config{InsecureSkipVerify: db.skipVerify}
	if len(db.caCert) > 0 {
		pem, err := os.ReadFile(db.caCert)
		if err != nil {
			return nil, fmt.Errorf("read ca_cert: %w", err)
		}
		tlsConfig.RootCAs = x509.NewCertPool()
		if !tlsConfig.RootCAs.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("no certificate found in ca_cert %s", db.caCert)
		}
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsConfig
	// The snapshot is a gzip file itself, save it exactly as it was sent.
	transport.DisableCompression = true

	return &http.Client{
		Transport: transport,
		Timeout:   db.timeout,
		// A standby node may redirect to the leader and the token goes along.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
				return errors.New("refused redirect from https to http")
			}
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			return nil
		},
	}, nil
}

// verifyVaultSnapshot checks that the snapshot is complete.
//
// Vault can fail after it has started to send the snapshot, in that case the
// response looks fine. SHA256SUMS.sealed is the last file Vault writes, the
// official client looks for it too.
func verifyVaultSnapshot(filePath string) error {
	f, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("incomplete snapshot: %w", err)
	}

	sealed := false
	archive := tar.NewReader(gz)
	for {
		header, err := archive.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("incomplete snapshot: %w", err)
		}
		if header.Name == "SHA256SUMS.sealed" && header.Size > 0 {
			sealed = true
		}
	}
	// Read up to the end to let gzip verify its checksum.
	if _, err := io.Copy(io.Discard, gz); err != nil {
		return fmt.Errorf("incomplete snapshot: %w", err)
	}
	if !sealed {
		return errors.New("incomplete snapshot: SHA256SUMS.sealed is missing")
	}
	return nil
}
