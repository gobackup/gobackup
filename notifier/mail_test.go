package notifier

import (
	"bufio"
	"encoding/base64"
	"fmt"
	"net"
	"net/smtp"
	"strings"
	"testing"

	"github.com/longbridgeapp/assert"
	"github.com/spf13/viper"
)

func Test_Mail(t *testing.T) {
	base := Base{
		viper: viper.New(),
	}

	base.viper.Set("username", "user@myhost.com")
	base.viper.Set("to", "to@myhost.com,to1@myhost.com")
	base.viper.Set("password", "this-is-password")
	base.viper.Set("host", "smtp.myhost.com")

	mail, err := NewMail(&base)
	assert.Nil(t, err)

	assert.Equal(t, "user@myhost.com", mail.from)
	assert.Equal(t, []string{"to@myhost.com", "to1@myhost.com"}, mail.to)
	assert.Equal(t, "user@myhost.com", mail.username)
	assert.Equal(t, "this-is-password", mail.password)
	assert.Equal(t, "smtp.myhost.com", mail.host)
	assert.Equal(t, "25", mail.port)

	assert.Equal(t, "smtp.myhost.com:25", mail.getAddr())

	auth := mail.getAuth("PLAIN")
	assert.NotNil(t, auth)

	base.viper.Set("from", "from@myhost.com")
	base.viper.Set("port", "587")

	mail, err = NewMail(&base)
	assert.Nil(t, err)

	assert.Equal(t, "from@myhost.com", mail.from)
	assert.Equal(t, "587", mail.port)
	assert.Equal(t, "smtp.myhost.com:587", mail.getAddr())

	body := mail.buildBody("This is title", "This is body")
	assert.Equal(t, "Content-Transfer-Encoding: base64\nContent-Type: text/plain; charset=\"utf-8\"\nFrom: from@myhost.com\nSubject: This is title\nTo: to@myhost.com,to1@myhost.com\nVGhpcyBpcyBib2R5", body)
}

func Test_Mail_GetAuth(t *testing.T) {
	mail := &Mail{username: "user@myhost.com", password: "this-is-password", host: "smtp.myhost.com"}
	server := &smtp.ServerInfo{Name: "smtp.myhost.com", TLS: true}

	auth := mail.getAuth("PLAIN LOGIN CRAM-MD5")
	assert.NotNil(t, auth)
	mech, _, err := auth.Start(server)
	assert.Nil(t, err)
	assert.Equal(t, "PLAIN", mech)

	auth = mail.getAuth("LOGIN CRAM-MD5")
	assert.NotNil(t, auth)
	mech, _, err = auth.Start(server)
	assert.Nil(t, err)
	assert.Equal(t, "LOGIN", mech)

	auth = mail.getAuth("CRAM-MD5")
	assert.NotNil(t, auth)
	mech, _, err = auth.Start(server)
	assert.Nil(t, err)
	assert.Equal(t, "CRAM-MD5", mech)

	auth = mail.getAuth("XOAUTH2")
	assert.NotNil(t, auth)
	mech, _, err = auth.Start(server)
	assert.Nil(t, err)
	assert.Equal(t, "PLAIN", mech)

	auth = mail.getAuth("")
	assert.NotNil(t, auth)
	mech, _, err = auth.Start(server)
	assert.Nil(t, err)
	assert.Equal(t, "PLAIN", mech)
}

func Test_CramMD5Auth(t *testing.T) {
	mail := &Mail{username: "user@myhost.com", password: "this-is-password", host: "smtp.myhost.com"}

	auth := mail.getAuth("CRAM-MD5")
	assert.NotNil(t, auth)

	mech, resp, err := auth.Start(&smtp.ServerInfo{Name: "smtp.myhost.com", TLS: false})
	assert.NotNil(t, err)
	assert.Empty(t, mech)
	assert.Nil(t, resp)

	auth = mail.getAuth("CRAM-MD5")
	mech, resp, err = auth.Start(&smtp.ServerInfo{Name: "localhost", TLS: false})
	assert.Nil(t, err)
	assert.Equal(t, "CRAM-MD5", mech)
	assert.Nil(t, resp)

	auth = mail.getAuth("CRAM-MD5")
	mech, resp, err = auth.Start(&smtp.ServerInfo{Name: "smtp.myhost.com", TLS: true})
	assert.Nil(t, err)
	assert.Equal(t, "CRAM-MD5", mech)
	assert.Nil(t, resp)
}

func Test_LoginAuth(t *testing.T) {
	auth := &loginAuth{username: "user@myhost.com", password: "this-is-password"}

	mech, resp, err := auth.Start(&smtp.ServerInfo{Name: "smtp.myhost.com", TLS: false})
	assert.NotNil(t, err)
	assert.Empty(t, mech)
	assert.Nil(t, resp)

	mech, resp, err = auth.Start(&smtp.ServerInfo{Name: "localhost", TLS: false})
	assert.Nil(t, err)
	assert.Equal(t, "LOGIN", mech)
	assert.Nil(t, resp)

	auth = &loginAuth{username: "user@myhost.com", password: "this-is-password"}
	mech, resp, err = auth.Start(&smtp.ServerInfo{Name: "smtp.myhost.com", TLS: true})
	assert.Nil(t, err)
	assert.Equal(t, "LOGIN", mech)
	assert.Nil(t, resp)

	resp, err = auth.Next([]byte("Username:"), true)
	assert.Nil(t, err)
	assert.Equal(t, "user@myhost.com", string(resp))

	resp, err = auth.Next([]byte("Password:"), true)
	assert.Nil(t, err)
	assert.Equal(t, "this-is-password", string(resp))

	resp, err = auth.Next([]byte("235"), false)
	assert.Nil(t, err)
	assert.Nil(t, resp)
}

type fakeSMTPResult struct {
	username string
	password string
	data     string
}

func startFakeSMTP(t *testing.T, authExt string) (host, port string, results <-chan fakeSMTPResult, stop func()) {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	assert.Nil(t, err)

	ch := make(chan fakeSMTPResult, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()

		r := bufio.NewReader(conn)
		write := func(line string) { fmt.Fprintf(conn, "%s\r\n", line) }
		var res fakeSMTPResult

		write("220 localhost ESMTP test")
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				break
			}
			raw := strings.TrimSpace(line)
			cmd := strings.ToUpper(raw)
			switch {
			case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
				write("250-localhost")
				if authExt != "" {
					write("250 AUTH " + authExt)
				} else {
					write("250 OK")
				}
			case strings.HasPrefix(cmd, "AUTH PLAIN"):
				parts := strings.Fields(raw)
				if len(parts) >= 3 {
					b, _ := base64.StdEncoding.DecodeString(parts[2])
					fields := strings.Split(string(b), "\x00")
					if len(fields) == 3 {
						res.username = fields[1]
						res.password = fields[2]
					}
				}
				write("235 2.7.0 Authentication successful")
			case cmd == "AUTH LOGIN":
				write("334 VXNlcm5hbWU6")
				l, _ := r.ReadString('\n')
				b, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(l))
				res.username = string(b)
				write("334 UGFzc3dvcmQ6")
				l, _ = r.ReadString('\n')
				b, _ = base64.StdEncoding.DecodeString(strings.TrimSpace(l))
				res.password = string(b)
				write("235 2.7.0 Authentication successful")
			case strings.HasPrefix(cmd, "MAIL FROM:"):
				write("250 OK")
			case strings.HasPrefix(cmd, "RCPT TO:"):
				write("250 OK")
			case cmd == "DATA":
				write("354 End data with <CR><LF>.<CR><LF>")
				var sb strings.Builder
				for {
					l, err := r.ReadString('\n')
					if err != nil {
						return
					}
					if strings.TrimRight(l, "\r\n") == "." {
						break
					}
					sb.WriteString(l)
				}
				res.data = sb.String()
				write("250 OK")
			case cmd == "QUIT":
				write("221 Bye")
				ch <- res
				return
			default:
				write("250 OK")
			}
		}
		ch <- res
	}()

	h, p, err := net.SplitHostPort(ln.Addr().String())
	assert.Nil(t, err)

	return h, p, ch, func() { ln.Close() }
}

func Test_Mail_NotifyWithLoginAuth(t *testing.T) {
	host, port, results, stop := startFakeSMTP(t, "LOGIN")
	defer stop()

	mail := &Mail{
		from:     "from@myhost.com",
		to:       []string{"to@myhost.com"},
		username: "user@myhost.com",
		password: "this-is-password",
		host:     host,
		port:     port,
	}

	err := mail.notify("This is title", "This is body")
	assert.Nil(t, err)

	res := <-results
	assert.Equal(t, "user@myhost.com", res.username)
	assert.Equal(t, "this-is-password", res.password)
	assert.Contains(t, res.data, "Subject: This is title")
	assert.Contains(t, res.data, base64.StdEncoding.EncodeToString([]byte("This is body")))
}

func Test_Mail_NotifyWithPlainFallback(t *testing.T) {
	host, port, results, stop := startFakeSMTP(t, "XOAUTH2")
	defer stop()

	mail := &Mail{
		from:     "from@myhost.com",
		to:       []string{"to@myhost.com"},
		username: "user@myhost.com",
		password: "this-is-password",
		host:     host,
		port:     port,
	}

	err := mail.notify("This is title", "This is body")
	assert.Nil(t, err)

	res := <-results
	assert.Equal(t, "user@myhost.com", res.username)
	assert.Equal(t, "this-is-password", res.password)
	assert.Contains(t, res.data, "Subject: This is title")
}
