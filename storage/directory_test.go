package storage

import (
	"bufio"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/gobackup/gobackup/config"
	"github.com/jlaffaye/ftp"
	"github.com/longbridgeapp/assert"
	"github.com/pkg/sftp"
	"github.com/spf13/viper"
	"github.com/studio-b12/gowebdav"
)

// Without a compressor the backup is a directory tree, and has the same name on every run.
var directoryLayouts = map[string][]string{
	"archive and database": {"archive.tar", "mysql/app/app.sql"},
	"only database":        {"mysql/app/app.sql", "mysql/app/users.sql", "redis/cache/dump.rdb"},
	"split":                {"db.tar-000", "db.tar-001"},
	"plain file":           nil,
}

// writeBackup creates a backup called name, and returns its path. Without files it is a plain file.
func writeBackup(t *testing.T, name string, files []string) string {
	t.Helper()
	archivePath := filepath.Join(t.TempDir(), name)
	paths := []string{archivePath}
	if len(files) != 0 {
		paths = nil
		for _, file := range files {
			paths = append(paths, filepath.Join(archivePath, file))
		}
	}
	for _, file := range paths {
		assert.NoError(t, os.MkdirAll(filepath.Dir(file), 0755))
		assert.NoError(t, os.WriteFile(file, []byte("backup"), 0600))
	}
	return archivePath
}

func keysOf(name string, files []string) []string {
	if len(files) == 0 {
		return []string{name}
	}
	keys := []string{}
	for _, file := range files {
		keys = append(keys, name+"/"+file)
	}
	return keys
}

// tree lists the files and empty directories in dir, without the state of the cycler.
func tree(t *testing.T, dir string) []string {
	t.Helper()
	names := []string{}
	err := fs.WalkDir(os.DirFS(dir), ".", func(name string, e fs.DirEntry, err error) error {
		if err != nil || name == "." {
			return err
		}
		if name == remoteStatePath {
			return fs.SkipDir
		}
		if e.IsDir() {
			entries, err := os.ReadDir(filepath.Join(dir, name))
			if err != nil || len(entries) != 0 {
				return err
			}
			name += "/"
		}
		names = append(names, name)
		return nil
	})
	assert.NoError(t, err)
	return names
}

func TestBase_fileKeys(t *testing.T) {
	for layout, files := range directoryLayouts {
		t.Run(layout, func(t *testing.T) {
			base, err := newBase(config.ModelConfig{}, writeBackup(t, "db", files), config.SubConfig{})
			assert.NoError(t, err)
			if len(files) == 0 {
				assert.Equal(t, 0, len(base.fileKeys))
			} else {
				assert.Equal(t, keysOf("db", files), base.fileKeys)
			}
		})
	}
}

// A backup that can't be listed must not count as a success.
func TestRunModel_unreadable_directory(t *testing.T) {
	archivePath := writeBackup(t, "db", directoryLayouts["archive and database"])
	assert.NoError(t, os.Chmod(filepath.Join(archivePath, "mysql"), 0))
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(archivePath, "mysql"), 0755) })
	if _, err := os.ReadDir(filepath.Join(archivePath, "mysql")); err == nil {
		t.Skip("running as root")
	}

	assert.NotNil(t, runModel(config.ModelConfig{Name: "db"}, archivePath, config.SubConfig{Type: "s3", Viper: viper.New()}))
}

func Test_dirsOf(t *testing.T) {
	assert.Equal(t, 0, len(dirsOf(nil)))
	assert.Equal(t, 0, len(dirsOf([]string{"db.tar"})))
	assert.Equal(t, []string{"db", "db/mysql", "db/mysql/app", "db/redis"},
		dirsOf([]string{"db/redis/dump.rdb", "db/mysql/app/app.sql", "db/mysql/app/b.sql", "db/archive.tar"}))
}

// The whole storage step against a small S3 server.
func TestRunModel_S3_directory(t *testing.T) {
	for layout, files := range directoryLayouts {
		t.Run(layout, func(t *testing.T) {
			newContainer(t)
			b := newFakeBucket(t)
			v := viper.New()
			for key, value := range map[string]any{
				"endpoint": b.url, "bucket": "b", "access_key_id": "x", "secret_access_key": "x", "max_retries": 0, "keep": 1,
			} {
				v.Set(key, value)
			}
			run := func(name string, files []string) {
				t.Helper()
				assert.NoError(t, runModel(config.ModelConfig{Name: "db"}, writeBackup(t, name, files), config.SubConfig{Type: "s3", Viper: v}))
			}
			stored := func() []string {
				keys := []string{}
				for key := range b.files {
					if key != testStateKey {
						keys = append(keys, key)
					}
				}
				sort.Strings(keys)
				return keys
			}

			run("01", files)
			assert.Equal(t, keysOf("01", files), stored())
			run("02", files)
			assert.Equal(t, keysOf("02", files), stored())
			run("02", files)
			assert.Equal(t, keysOf("02", files), stored())
		})
	}
}

// Storages with real directories: they have to be created before the upload, and removed with the last file in them.
func TestDirectory_upload_and_expire(t *testing.T) {
	storages := map[string]func(t *testing.T, root string, base Base) Storage{
		"sftp": func(t *testing.T, root string, base Base) Storage {
			return &SFTP{Base: base, path: root, client: newSFTPClient(t)}
		},
		"ftp": func(t *testing.T, root string, base Base) Storage {
			return &FTP{Base: base, path: "/backups", client: newFTPClient(t, root)}
		},
		"webdav": func(t *testing.T, root string, base Base) Storage {
			srv := httptest.NewServer(webdavDir(root))
			t.Cleanup(srv.Close)
			return &WebDAV{Base: base, path: "/", client: gowebdav.NewClient(srv.URL, "", "")}
		},
	}

	for name, newStorage := range storages {
		for layout, files := range directoryLayouts {
			t.Run(name+"/"+layout, func(t *testing.T) {
				newContainer(t)
				root := t.TempDir()
				run := func(backup string, files []string) {
					t.Helper()
					base, err := newBase(config.ModelConfig{Name: "db"}, writeBackup(t, backup, files), config.SubConfig{Viper: viper.New()})
					assert.NoError(t, err)
					s := newStorage(t, root, base)
					assert.NoError(t, s.upload(backup))
					base.cycler.run(s, backup, base.fileKeys, 1, s.delete)
				}

				run("01", files)
				assert.Equal(t, keysOf("01", files), tree(t, root))
				run("02", files)
				assert.Equal(t, keysOf("02", files), tree(t, root))
			})
		}
	}
}

// Local copies the backup as a whole, only the removal depends on fileKeys.
func TestLocal_expire_directory(t *testing.T) {
	for layout, files := range directoryLayouts {
		t.Run(layout, func(t *testing.T) {
			newContainer(t)
			s := &Local{path: t.TempDir()}
			cycler := Cycler{}
			for _, name := range []string{"01", "02"} {
				base, err := newBase(config.ModelConfig{}, writeBackup(t, name, files), config.SubConfig{})
				assert.NoError(t, err)
				s.Base = base
				assert.NoError(t, s.upload(name))
				cycler.run(nil, name, base.fileKeys, 1, s.delete)
			}
			assert.Equal(t, keysOf("02", files), tree(t, s.path))
		})
	}
}

// With the same name, only what the newer backup does not have may go.
func TestCycler_expire_directory_with_reused_name(t *testing.T) {
	newContainer(t)
	deleted := []string{}
	cycler := Cycler{isLoaded: true, packages: PackageList{{
		FileKey:  "db",
		FileKeys: []string{"db/archive.tar", "db/mysql/app/app.sql", "db/mysql/old/old.sql", "db/redis/dump.rdb"},
	}}}
	cycler.run(nil, "db", []string{"db/archive.tar", "db/mysql/app/app.sql"}, 1, func(fileKey string) error {
		deleted = append(deleted, fileKey)
		return nil
	})

	assert.Equal(t, []string{"db/mysql/old/old.sql", "db/redis/dump.rdb", "db/redis/", "db/mysql/old/"}, deleted)
}

func TestCycler_failed_subdirectory_delete_is_not_retried(t *testing.T) {
	newContainer(t)
	cycler := Cycler{packages: PackageList{{FileKey: "01", FileKeys: []string{"01/mysql/app/app.sql"}}}}
	cycler.run(nil, "02", nil, 1, func(fileKey string) error {
		if strings.HasSuffix(fileKey, "/") {
			return fmt.Errorf("directory not empty")
		}
		return nil
	})

	assert.Equal(t, 1, len(cycler.packages))
	assert.Equal(t, "02", cycler.packages[0].FileKey)
}

func TestSCP_shellPath(t *testing.T) {
	s := &SCP{path: "~/backups"}
	assert.Equal(t, `~/backups/"db/my app.sql"`, s.shellPath("db/my app.sql"))
	assert.Equal(t, `~/backups/"db/mysql/"`, s.shellPath("db/mysql/"))
	assert.Equal(t, `~/backups/"db/it's.sql"`, s.shellPath("db/it's.sql"))
	s.path = ""
	assert.Equal(t, `"db.tar"`, s.shellPath("db.tar"))
}

func newSFTPClient(t *testing.T) *sftp.Client {
	serverConn, clientConn := net.Pipe()
	server, err := sftp.NewServer(serverConn)
	assert.NoError(t, err)
	go func() { _ = server.Serve() }()
	client, err := sftp.NewClientPipe(clientConn, clientConn)
	assert.NoError(t, err)
	t.Cleanup(func() {
		_ = serverConn.Close()
		_ = clientConn.Close()
	})
	return client
}

// webdavDir is a small WebDAV server. As in the protocol, DELETE of a directory removes all that is in it.
func webdavDir(root string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := filepath.Join(root, r.URL.Path)
		status := http.StatusCreated
		switch r.Method {
		case "MKCOL":
			if _, err := os.Stat(name); err == nil {
				status = http.StatusMethodNotAllowed
			} else if os.Mkdir(name, 0755) != nil {
				status = http.StatusConflict
			}
		case http.MethodPut:
			body, _ := io.ReadAll(r.Body)
			if os.WriteFile(name, body, 0600) != nil {
				status = http.StatusConflict
			}
		case http.MethodDelete:
			_ = os.RemoveAll(name)
			status = http.StatusNoContent
		}
		w.WriteHeader(status)
	}
}

// newFTPClient connects to a small FTP server that has root as /backups.
func newFTPClient(t *testing.T, root string) *ftp.ServerConn {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		if conn, err := listener.Accept(); err == nil {
			serveFTPDir(conn, root)
		}
	}()

	client, err := ftp.Dial(listener.Addr().String())
	assert.NoError(t, err)
	assert.NoError(t, client.Login("u", "p"))
	return client
}

func serveFTPDir(conn net.Conn, root string) {
	defer conn.Close()
	reply := func(format string, args ...any) { fmt.Fprintf(conn, format+"\r\n", args...) }
	result := func(code int, err error) {
		if err != nil {
			code = 550
		}
		reply("%d %v", code, err)
	}
	reply("220 ready")

	var data net.Listener
	for scanner := bufio.NewScanner(conn); scanner.Scan(); {
		cmd, arg, _ := strings.Cut(scanner.Text(), " ")
		name := filepath.Join(root, strings.TrimPrefix(path.Clean(arg), "/backups"))
		switch cmd {
		case "USER":
			reply("230 ok")
		case "TYPE":
			reply("200 ok")
		case "FEAT":
			reply("211-Features\r\n MLST type*;size*;\r\n211 End")
		case "MLST":
			if _, err := os.Stat(name); err != nil {
				reply("550 No such file or directory")
			} else {
				reply("250-Details\r\n Type=dir;Size=0; %s\r\n250 End", arg)
			}
		case "MKD":
			result(257, os.Mkdir(name, 0755))
		case "DELE", "RMD":
			result(250, os.Remove(name))
		case "EPSV":
			data, _ = net.Listen("tcp", "127.0.0.1:0")
			reply("229 ok (|||%d|)", data.Addr().(*net.TCPAddr).Port)
		case "STOR":
			file, err := os.Create(name)
			if err != nil {
				_ = data.Close()
				reply("550 %v", err)
				continue
			}
			reply("150 ok")
			if dataConn, err := data.Accept(); err == nil {
				_, _ = io.Copy(file, dataConn)
				_ = dataConn.Close()
			}
			_ = data.Close()
			_ = file.Close()
			reply("226 done")
		default:
			reply("502 not implemented")
		}
	}
}
