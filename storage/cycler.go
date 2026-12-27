package storage

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gobackup/gobackup/config"
	"github.com/gobackup/gobackup/helper"
	"github.com/gobackup/gobackup/logger"
)

type PackageList []Package

// When `FileKeys` is not empty, `FileKey` is the directory
type Package struct {
	FileKey   string    `json:"file_key"`
	FileKeys  []string  `json:"file_keys,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

var (
	cyclerPath = filepath.Join(config.GoBackupDir, "cycler")
	// Remote state path prefix used for storing cycler state on remote storage
	remoteStatePath = ".gobackup-state"
)

type Cycler struct {
	name     string
	packages PackageList
	isLoaded bool
}

func (c *Cycler) add(fileKey string, fileKeys []string) {
	c.packages = append(c.packages, Package{
		FileKey:   fileKey,
		FileKeys:  fileKeys,
		CreatedAt: time.Now(),
	})
}

func (c *Cycler) shiftByKeep(keep int) (first *Package) {
	total := len(c.packages)
	if total <= keep {
		return nil
	}

	first, c.packages = &c.packages[0], c.packages[1:]
	return
}

func (c *Cycler) run(storage Storage, fileKey string, fileKeys []string, keep int, deletePackage func(fileKey string) error) {
	logger := logger.Tag("Cycler")

	cyclerFileName := filepath.Join(cyclerPath, c.name+".json")
	remoteStateKey := filepath.Join(remoteStatePath, c.name+".json")

	c.loadRemote(storage, cyclerFileName, remoteStateKey)
	c.add(fileKey, fileKeys)
	defer c.saveRemote(storage, cyclerFileName, remoteStateKey)

	if keep == 0 {
		return
	}

	var failed PackageList
	for {
		pkg := c.shiftByKeep(keep)
		if pkg == nil {
			break
		}

		isFailed := false
		fk := pkg.FileKey
		if len(pkg.FileKeys) != 0 && !strings.HasSuffix(fk, "/") {
			fk += "/"
		}
		for _, k := range append(pkg.FileKeys, fk) {
			// Names can repeat, depending on `filename_format`
			if c.isInUse(k) {
				logger.Warnf("Skip remove %s: a newer backup has the same name", k)
				continue
			}

			// deletePackage() should handle directory case which has `/` suffix
			err := deletePackage(k)
			if err != nil {
				logger.Warnf("Remove %s failed: %v", k, err)
				// Only files are worth a retry, a directory left behind may hold files that are not ours
				if len(pkg.FileKeys) == 0 || k != fk {
					isFailed = true
				}
			} else {
				logger.Info("Removed", k)
			}
		}

		if isFailed {
			failed = append(failed, *pkg)
		}
	}

	// Back to the front as the oldest, so the next run tries them again
	c.packages = append(failed, c.packages...)
}

// isInUse reports whether a package still in the list has this file or directory.
func (c *Cycler) isInUse(key string) bool {
	key = strings.TrimSuffix(key, "/")
	for _, pkg := range c.packages {
		if strings.TrimSuffix(pkg.FileKey, "/") == key || slices.Contains(pkg.FileKeys, key) {
			return true
		}
	}
	return false
}

// loadRemote tries to load cycler state from remote storage first,
// falls back to local state if remote is unavailable.
// This ensures retention policy works correctly in containerized environments
// where local filesystem is ephemeral.
func (c *Cycler) loadRemote(storage Storage, cyclerFileName string, remoteStateKey string) {
	logger := logger.Tag("Cycler")

	// Load from remote storage
	if storage == nil {
		logger.Error("Failed to load remote because storage is nil")
		return
	}

	// Local has no download URL, its state is a file in the storage path.
	// Only used without a list of our own, e.g. in a new container: hosts that share
	// a storage path each keep their own backups.
	if local, ok := storage.(*Local); ok {
		c.load(cyclerFileName)
		if len(c.packages) > 0 {
			return
		}

		var packages PackageList
		remoteData, err := os.ReadFile(filepath.Join(local.path, remoteStateKey))
		if err == nil {
			err = json.Unmarshal(remoteData, &packages)
		}
		if err == nil {
			logger.Info("Loaded cycler state from remote storage")
			c.packages = packages
			c.isLoaded = true
			c.save(cyclerFileName)
		} else if errors.Is(err, os.ErrNotExist) {
			logger.Info("Remote cycler state not found")
		} else {
			logger.Warnf("Failed to read remote cycler state: %v", err)
		}
		return
	}

	// Prepend the storage path so the key matches what upload() writes.
	// upload() does filepath.Join(s.path, fileKey) internally, but download()
	// takes the full key as-is (it also serves the public Download API which
	// already receives full paths from list()). Without this correction,
	// loadRemote misses the file whenever s.path is non-empty and silently
	// falls back to an empty local state, so keep never takes effect.
	fullRemoteKey := remoteStateKey
	if base := getBaseFromStorage(storage); base != nil && base.viper != nil {
		if storagePath := base.viper.GetString("path"); storagePath != "" {
			fullRemoteKey = filepath.Join(storagePath, remoteStateKey)
		}
	}

	// Use download method to get a presigned URL
	url, err := storage.download(fullRemoteKey)
	if err == nil && url != "" {
		// Fetch the data from the URL
		resp, err := http.Get(url)
		if err == nil {
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				remoteData, err := io.ReadAll(resp.Body)
				if err == nil && len(remoteData) > 0 {
					if err := json.Unmarshal(remoteData, &c.packages); err == nil {
						logger.Info("Loaded cycler state from remote storage")
						c.isLoaded = true
						// Also save to local for faster access next time
						c.save(cyclerFileName)
						return
					}
					logger.Warnf("Failed to unmarshal remote cycler state: %v", err)
				}
			} else {
				logger.Infof("Remote cycler state not found (HTTP %d), falling back to local", resp.StatusCode)
			}
		} else {
			logger.Infof("Failed to fetch remote cycler state: %v, falling back to local", err)
		}
	} else if err != nil {
		logger.Infof("Remote cycler state not found or unavailable: %v, falling back to local", err)
	}

	// Fall back to local state
	c.load(cyclerFileName)
}

func (c *Cycler) load(cyclerFileName string) {
	logger := logger.Tag("Cycler")

	if err := helper.MkdirP(cyclerPath); err != nil {
		logger.Errorf("Failed to mkdir cycler path %s: %v", cyclerPath, err)
		return
	}

	// write example JSON if not exist
	if !helper.IsExistsPath(cyclerFileName) {
		if err := os.WriteFile(cyclerFileName, []byte("[]"), 0660); err != nil {
			logger.Errorf("Failed to write file %s: %v", cyclerFileName, err)
			return
		}
	}

	f, err := os.ReadFile(cyclerFileName)
	if err != nil {
		logger.Error("Load cycler.json failed:", err)
		return
	}
	err = json.Unmarshal(f, &c.packages)
	if err != nil {
		logger.Error("Unmarshal cycler.json failed:", err)
	}
	c.isLoaded = true
}

// saveRemote saves cycler state to both remote storage and local filesystem.
// Remote storage ensures persistence across container restarts.
// Local storage provides faster access and serves as a fallback.
func (c *Cycler) saveRemote(storage Storage, cyclerFileName string, remoteStateKey string) {
	logger := logger.Tag("Cycler")

	if !c.isLoaded {
		logger.Warn("Skip save cycler.json because it is not loaded")
		return
	}

	if storage == nil {
		logger.Error("Failed save to remote because storage is nil")
		return
	}

	data, err := json.Marshal(&c.packages)
	if err != nil {
		logger.Error("Marshal packages to cycler.json failed: ", err)
		return
	}

	if err := helper.MkdirP(cyclerPath); err != nil {
		logger.Errorf("Failed to mkdir cycler path %s: %v", cyclerPath, err)
	}

	// Create a temporary directory for the state file
	tmpDir, err := os.MkdirTemp(cyclerPath, "cycler-state-*")
	if err != nil {
		logger.Warnf("Failed to create temp directory for state: %v", err)
	} else {
		defer os.RemoveAll(tmpDir) // Clean up temp directory

		// upload method expects file at filepath.Join(filepath.Dir(s.archivePath), fileKey)
		// and uploads to filepath.Join(s.path, fileKey)
		// So we need to create the file at the path that matches remoteStateKey structure
		tmpFilePath := filepath.Join(tmpDir, remoteStateKey)

		// Create parent directories if needed
		if err := os.MkdirAll(filepath.Dir(tmpFilePath), 0755); err != nil {
			logger.Warnf("Failed to create temp directory structure: %v", err)
		} else {
			// Write state data to temp file
			if err := os.WriteFile(tmpFilePath, data, 0660); err != nil {
				logger.Warnf("Failed to write state to temp file: %v", err)
			} else {
				// Get the storage's Base to temporarily modify archivePath
				// upload method uses filepath.Dir(s.archivePath) as the base directory
				base := getBaseFromStorage(storage)
				if base != nil {
					originalArchivePath := base.archivePath
					originalFileKeys := base.fileKeys
					// Set archivePath so filepath.Dir(archivePath) = tmpDir, making
					// upload read from tmpDir/remoteStateKey.
					base.archivePath = filepath.Join(tmpDir, "dummy")
					// Clear fileKeys so upload() uses the remoteStateKey argument
					// directly instead of iterating over the original backup chunks.
					base.fileKeys = nil

					if err := storage.upload(remoteStateKey); err != nil {
						logger.Warnf("Failed to save cycler state to remote storage: %v", err)
					} else {
						logger.Info("Saved cycler state to remote storage")
					}

					base.archivePath = originalArchivePath
					base.fileKeys = originalFileKeys
				} else {
					logger.Warn("Failed to get Base from storage for state upload")
				}
			}
		}
	}

	// Always save locally as well
	c.save(cyclerFileName)
}

func (c *Cycler) save(cyclerFileName string) {
	logger := logger.Tag("Cycler")

	if err := helper.MkdirP(cyclerPath); err != nil {
		logger.Errorf("Failed to mkdir cycler path %s: %v", cyclerPath, err)
		return
	}

	data, err := json.Marshal(&c.packages)
	if err != nil {
		logger.Error("Marshal packages to cycler.json failed: ", err)
		return
	}

	err = os.WriteFile(cyclerFileName, data, 0660)
	if err != nil {
		logger.Error("Save cycler.json failed: ", err)
		return
	}
}

// getBaseFromStorage extracts the Base struct from a Storage implementation
// This is a helper to access the Base struct which is embedded in storage implementations
func getBaseFromStorage(s Storage) *Base {
	switch v := s.(type) {
	case *S3:
		return &v.Base
	case *GCS:
		return &v.Base
	case *Azure:
		return &v.Base
	case *Local:
		return &v.Base
	case *WebDAV:
		return &v.Base
	case *FTP:
		return &v.Base
	case *SCP:
		return &v.Base
	case *SFTP:
		return &v.Base
	default:
		return nil
	}
}
