package storage

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	gcs "cloud.google.com/go/storage"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/jlaffaye/ftp"
	"github.com/longbridgeapp/assert"
	"github.com/pkg/sftp"
	"github.com/spf13/viper"
	"google.golang.org/api/option"
)

// newRefusingServer answers 404 for keys with "gone" in the name, and 403 for any other.
func newRefusingServer(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "gone") {
			w.Header().Set("x-ms-error-code", "BlobNotFound")
			w.WriteHeader(http.StatusNotFound)
		} else {
			w.Header().Set("x-ms-error-code", "AuthorizationFailure")
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestDelete_S3_missing(t *testing.T) {
	v := viper.New()
	v.Set("endpoint", newRefusingServer(t))
	v.Set("bucket", "b")
	v.Set("access_key_id", "x")
	v.Set("secret_access_key", "x")
	s := &S3{Base: Base{viper: v}}
	assert.NoError(t, s.open())

	assert.NoError(t, s.delete("gone.tar"))
	assert.NotNil(t, s.delete("refused.tar"))
}

func TestDelete_GCS_missing(t *testing.T) {
	client, err := gcs.NewClient(context.Background(), option.WithEndpoint(newRefusingServer(t)), option.WithoutAuthentication())
	assert.NoError(t, err)
	s := &GCS{bucket: "b", client: client}

	assert.NoError(t, s.delete("gone.tar"))
	assert.NotNil(t, s.delete("refused.tar"))
}

func TestDelete_Azure_missing(t *testing.T) {
	client, err := azblob.NewClientWithNoCredential(newRefusingServer(t), nil)
	assert.NoError(t, err)
	s := &Azure{container: "c", client: client}

	assert.NoError(t, s.delete("gone.tar"))
	assert.NotNil(t, s.delete("refused.tar"))
}

func TestDelete_Local_missing(t *testing.T) {
	dir := t.TempDir()
	assert.NoError(t, os.MkdirAll(filepath.Join(dir, "refused", "x"), 0755))
	s := &Local{path: dir}

	assert.NoError(t, s.delete("gone.tar"))
	assert.NoError(t, s.delete("gone/gone.tar"))
	assert.NotNil(t, s.delete("refused"))
}

func TestDelete_SFTP_missing(t *testing.T) {
	dir := t.TempDir()
	assert.NoError(t, os.MkdirAll(filepath.Join(dir, "refused", "x"), 0755))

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
	s := &SFTP{path: dir, client: client}

	assert.NoError(t, s.delete("gone.tar"))
	assert.NoError(t, s.delete("gone/gone.tar"))
	assert.NotNil(t, s.delete("refused"))
}

// serveFTP refuses every DELE with 550, and lists what `dirs` holds.
func serveFTP(conn net.Conn, dirs map[string][]string) {
	defer conn.Close()
	reply := func(format string, args ...any) { fmt.Fprintf(conn, format+"\r\n", args...) }
	reply("220 ready")

	var data net.Listener
	for scanner := bufio.NewScanner(conn); scanner.Scan(); {
		cmd, arg, _ := strings.Cut(scanner.Text(), " ")
		switch cmd {
		case "USER":
			reply("230 ok")
		case "DELE":
			reply("550 refused")
		case "EPSV":
			data, _ = net.Listen("tcp", "127.0.0.1:0")
			reply("229 ok (|||%d|)", data.Addr().(*net.TCPAddr).Port)
		case "LIST":
			names, ok := dirs[arg]
			if !ok {
				_ = data.Close()
				reply("550 no such directory")
				continue
			}
			reply("150 ok")
			dataConn, err := data.Accept()
			_ = data.Close()
			if err != nil {
				return
			}
			for _, name := range names {
				fmt.Fprintf(dataConn, "-rw-r--r-- 1 u g 6 Jan 01 2024 %s\r\n", path.Base(name))
			}
			_ = dataConn.Close()
			reply("226 done")
		case "TYPE":
			reply("200 ok")
		default:
			reply("502 not implemented")
		}
	}
}

func TestDelete_FTP_missing(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			serveFTP(conn, map[string][]string{
				"/backups":    {"01", "refused.tar"},
				"/backups/01": {"a"},
			})
		}
	}()

	client, err := ftp.Dial(listener.Addr().String())
	assert.NoError(t, err)
	assert.NoError(t, client.Login("u", "p"))
	s := &FTP{path: "/backups", client: client}

	assert.NoError(t, s.delete("gone.tar"))
	assert.NoError(t, s.delete("01/gone"))
	assert.NoError(t, s.delete("gone/gone"))
	assert.NotNil(t, s.delete("refused.tar"))
	assert.NotNil(t, s.delete("01/a"))

	// The backup directory itself can't be listed, so nothing is known
	s.path = "/other"
	assert.NotNil(t, s.delete("gone.tar"))
}
