package storage

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net/textproto"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/jlaffaye/ftp"

	"github.com/gobackup/gobackup/helper"
	"github.com/gobackup/gobackup/logger"
)

// FTP storage
//
// type: ftp
// path: /backups
// host: ftp.your-host.com
// port: 21
// timeout: 30
// username:
// password:
// tls:
// explicit_tls:
// no_check_certificate:
type FTP struct {
	Base
	path              string
	host              string
	port              string
	username          string
	password          string
	tls               bool
	explicitTLS       bool
	skipVerifyTLSCert bool

	client *ftp.ServerConn
}

func (s *FTP) open() error {
	s.viper.SetDefault("port", "21")
	s.viper.SetDefault("timeout", 300)
	s.viper.SetDefault("path", "/")

	s.host = helper.CleanHost(s.viper.GetString("host"))
	s.port = s.viper.GetString("port")
	s.path = s.viper.GetString("path")
	s.username = s.viper.GetString("username")
	s.password = s.viper.GetString("password")
	s.tls = s.viper.GetBool("tls")
	s.explicitTLS = s.viper.GetBool("explicit_tls")
	s.skipVerifyTLSCert = s.viper.GetBool("no_check_certificate")

	if len(s.host) == 0 || len(s.username) == 0 || len(s.password) == 0 {
		return fmt.Errorf("FTP host, username or password is empty")
	}

	var options []ftp.DialOption
	timeout := s.viper.GetDuration("timeout") * time.Second
	options = append(options, ftp.DialWithTimeout(timeout))

	// FTP Over TLS / FTPS
	var tlsConfig *tls.Config
	if s.tls || s.explicitTLS {
		tlsConfig = &tls.Config{
			ServerName:         s.host,
			InsecureSkipVerify: s.skipVerifyTLSCert,
		}
	}
	if s.tls {
		options = append(options, ftp.DialWithTLS(tlsConfig))
	} else if s.explicitTLS {
		options = append(options, ftp.DialWithExplicitTLS(tlsConfig))
	}

	client, err := ftp.Dial(s.host+":"+s.port, options...)
	if err != nil {
		return err
	}

	if err := client.Login(s.username, s.password); err != nil {
		return err
	}

	s.client = client

	return s.mkdir(s.path)
}

func (s *FTP) close() {
	if err := s.client.Quit(); err != nil {
		logger.Errorf("FTP close error: %v", err.Error())
	}
}

func (s *FTP) mkdir(rpath string) error {
	logger := logger.Tag("FTP")
	_, err := s.client.GetEntry(rpath)
	logger.Debugf("GetEntry %s: %v", rpath, err)

	// The text of a 550 depends on the server
	var ftpErr *textproto.Error
	if errors.As(err, &ftpErr) && ftpErr.Code == ftp.StatusFileUnavailable {
		return s.client.MakeDir(rpath)
	}
	return err
}

func (s *FTP) upload(fileKey string) error {
	logger := logger.Tag("FTP")
	logger.Info("-> Uploading...")

	var fileKeys []string
	if len(s.fileKeys) != 0 {
		// directory
		// 2022.12.04.07.09.47/2022.12.04.07.09.47.tar.xz-000
		fileKeys = s.fileKeys

		// mkdir
		for _, dir := range dirsOf(fileKeys) {
			if err := s.mkdir(filepath.Join(s.path, dir)); err != nil {
				return err
			}
		}
	} else {
		// file
		// 2022.12.04.07.09.25.tar.xz
		fileKeys = append(fileKeys, fileKey)
	}

	for _, key := range fileKeys {
		sourcePath := filepath.Join(filepath.Dir(s.archivePath), key)
		remotePath := filepath.Join(s.path, key)

		f, err := os.Open(sourcePath)
		if err != nil {
			return fmt.Errorf("failed to open file %q, %v", sourcePath, err)
		}
		defer f.Close()

		progress := helper.NewProgressBar(logger, f)
		if err := s.client.Stor(remotePath, progress.Reader); err != nil {
			return progress.Errorf("upload failed %v", err)
		}
		progress.Done(remotePath)
		// A directory can have many files, do not keep them all open
		_ = f.Close()
	}

	logger.Info("Store succeeded")
	return nil
}

func (s *FTP) delete(fileKey string) error {
	logger := logger.Tag("FTP")
	remotePath := path.Join(s.path, fileKey)
	logger.Info("-> remove", remotePath)
	if !strings.HasSuffix(fileKey, "/") {
		// file
		err := s.client.Delete(remotePath)
		// 550 means "not found" or "no access"
		var ftpErr *textproto.Error
		if errors.As(err, &ftpErr) && ftpErr.Code == ftp.StatusFileUnavailable && s.isMissing(remotePath) {
			return nil
		}
		return err
	}

	// directory
	return s.client.RemoveDir(remotePath)
}

// isMissing reports whether the file, or its directory inside s.path, is gone.
func (s *FTP) isMissing(remotePath string) bool {
	parent := path.Dir(remotePath)
	entries, err := s.client.List(parent)
	if err != nil {
		return len(parent) > len(path.Clean(s.path)) && s.isMissing(parent)
	}

	for _, entry := range entries {
		if path.Base(entry.Name) == path.Base(remotePath) {
			return false
		}
	}
	return true
}

// list files
func (s *FTP) list(parent string) ([]FileItem, error) {
	remotePath := path.Join(s.path, parent)

	entries, err := s.client.List(remotePath)
	if err != nil {
		return nil, err
	}

	var items []FileItem
	for _, entry := range entries {
		if entry.Type == ftp.EntryTypeFile {
			items = append(items, FileItem{
				Filename:     entry.Name,
				Size:         int64(entry.Size),
				LastModified: entry.Time,
			})
		}
	}

	return items, nil
}

// Get FTP download URL
func (s *FTP) download(fileKey string) (string, error) {
	return "", fmt.Errorf("FTP download is not supported")
}
