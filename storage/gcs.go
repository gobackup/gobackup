package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"
	"golang.org/x/oauth2/google"

	"github.com/gobackup/gobackup/helper"
	"github.com/gobackup/gobackup/logger"
)

// GCS - Google Clound storage
//
// type: gcs
// bucket: gobackup-test
// path: backups
// credentials: { ... }
// credentials_file:
// timeout: 300
type GCS struct {
	Base
	bucket  string
	path    string
	timeout time.Duration
	client  *storage.Client
	// Reading the cycler state was forbidden, so there may be one that must not be replaced
	isStateForbidden bool
}

func (s *GCS) open() (err error) {
	// https://cloud.google.com/storage/docs/locations
	s.viper.SetDefault("timeout", "300")

	timeout := s.viper.GetInt("timeout")
	s.timeout = time.Duration(timeout) * time.Second
	s.path = s.viper.GetString("path")
	s.bucket = s.viper.GetString("bucket")
	ctx := context.Background()

	credentials := s.viper.GetString("credentials")
	credentialsFile := s.viper.GetString("credentials_file")

	var opt option.ClientOption
	if len(credentials) != 0 {
		opt = option.WithCredentialsJSON([]byte(credentials))
	} else if len(credentialsFile) != 0 {
		opt = option.WithCredentialsFile(credentialsFile)
	} else {
		// Defaults to search for credentials in several locations: https://pkg.go.dev/golang.org/x/oauth2/google#FindDefaultCredentials
		// of which of interest to us are:
		// 1. A JSON file whose path is specified by the GOOGLE_APPLICATION_CREDENTIALS environment variable, similar to how credentials_file works
		// 4. Fetches credentials from the metadata server which allows us to assign a GCP Service Account to an instance where gobackup runs,
		//    thus avoiding the need to add use a static secret
		creds, err := google.FindDefaultCredentials(ctx, storage.ScopeReadWrite)
		if err != nil {
			return fmt.Errorf("Cannot find default application credentials: %v", err)
		}
		opt = option.WithCredentials(creds)
	}

	s.client, err = storage.NewClient(ctx, opt)
	if err != nil {
		return err
	}

	return
}

func (s *GCS) close() {
	s.client.Close()
}

func (s *GCS) upload(fileKey string) (err error) {
	logger := logger.Tag("GCS")

	var ctx = context.Background()
	var cancel context.CancelFunc

	if s.timeout.Seconds() > 0 {
		logger.Info(fmt.Sprintf("timeout: %s", s.timeout))
		ctx, cancel = context.WithTimeout(ctx, s.timeout)
		defer cancel()
	}

	var fileKeys []string
	if len(s.fileKeys) != 0 {
		// directory
		// 2022.12.04.07.09.47/2022.12.04.07.09.47.tar.xz-000
		fileKeys = s.fileKeys
	} else {
		// file
		// 2022.12.04.07.09.25.tar.xz
		fileKeys = append(fileKeys, fileKey)
	}

	for _, key := range fileKeys {
		sourcePath := filepath.Join(filepath.Dir(s.archivePath), key)
		remotePath := filepath.Join(s.path, key)

		// Open file
		f, err := os.Open(sourcePath)
		if err != nil {
			return fmt.Errorf("GCS failed to open file %q, %v", sourcePath, err)
		}
		defer f.Close()

		progress := helper.NewProgressBar(logger, f)
		// Replace an existing object, like the other storages do: the cycler state always has the same name.
		// Without a precondition the client only retries when told to, which is safe as every try writes the same data.
		object := s.client.Bucket(s.bucket).Object(remotePath).Retryer(storage.WithPolicy(storage.RetryAlways))
		if s.isStateForbidden && filepath.Dir(key) == remoteStatePath {
			// Only create the state, it may be one that could not be read
			object = object.If(storage.Conditions{DoesNotExist: true})
		}
		writer := object.NewWriter(ctx)

		if _, err = io.Copy(writer, progress.Reader); err != nil {
			return progress.Errorf("GCS upload error: %v", err)
		}
		if err := writer.Close(); err != nil {
			return progress.Errorf("GCS upload Writer.Close: %v", err)
		}
		progress.Done(remotePath)
	}

	return nil
}

func (s *GCS) delete(fileKey string) (err error) {
	// No need to remove empty directory
	if !strings.HasSuffix(fileKey, "/") {
		remotePath := filepath.Join(s.path, fileKey)
		object := s.client.Bucket(s.bucket).Object(remotePath)
		if err = object.Delete(context.Background()); err != nil && !errors.Is(err, storage.ErrObjectNotExist) {
			return fmt.Errorf("GCS failed to delete file %q, %v", remotePath, err)
		}
	}

	return nil
}

// List all files in the bucket
func (s *GCS) list(parent string) ([]FileItem, error) {
	var files []FileItem
	remotePath := filepath.Join(s.path, parent)

	it := s.client.Bucket(s.bucket).Objects(context.Background(), &storage.Query{Prefix: remotePath})
	for {
		attrs, err := it.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			return nil, err
		}

		file := FileItem{
			Filename:     attrs.Name,
			Size:         attrs.Size,
			LastModified: attrs.Created,
		}

		files = append(files, file)
	}

	return files, nil
}

// Generate a sign URL for download
func (s *GCS) download(fileKey string) (string, error) {
	return s.client.Bucket(s.bucket).SignedURL(fileKey, &storage.SignedURLOptions{
		Method:  http.MethodGet,
		Expires: time.Now().Add(time.Hour * 1),
	})
}

// readState reads the cycler state at the full remote path.
// It returns no data and no error if there is no state yet, and errStateForbidden
// if there may be one.
//
// It does not use a signed URL, because credentials without a private key, like
// those of the metadata server, may not be allowed to sign.
func (s *GCS) readState(remotePath string) ([]byte, error) {
	ctx := context.Background()
	if s.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.timeout)
		defer cancel()
	}

	// fetchState does the retries
	object := s.client.Bucket(s.bucket).Object(remotePath).Retryer(storage.WithPolicy(storage.RetryNever))
	reader, err := object.NewReader(ctx)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return nil, nil
	}
	var apiErr *googleapi.Error
	if errors.As(err, &apiErr) && apiErr.Code == http.StatusForbidden {
		// Also the answer for a missing object when listing is not allowed
		s.isStateForbidden = true
		return nil, errStateForbidden
	}
	if err != nil {
		return nil, err
	}
	defer reader.Close()

	return io.ReadAll(reader)
}
