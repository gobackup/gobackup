package notifier

import (
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"sort"
	"strings"
)

type Mail struct {
	// Base is the base notifier
	from     string
	to       []string
	username string
	password string
	host     string
	port     string
	tls      bool
}

func NewMail(base *Base) (*Mail, error) {
	base.viper.SetDefault("port", "25")

	username := base.viper.GetString("username")
	if len(username) == 0 {
		return nil, fmt.Errorf("username is required for mail notifier")
	}

	from := base.viper.GetString("from")
	if len(from) == 0 {
		from = username
	}

	return &Mail{
		username: username,
		password: base.viper.GetString("password"),
		to:       strings.Split(base.viper.GetString("to"), ","),
		from:     from,
		host:     base.viper.GetString("host"),
		port:     base.viper.GetString("port"),
		tls:      base.viper.GetBool("tls"),
	}, nil
}

func (s Mail) getAddr() string {
	return fmt.Sprintf("%s:%s", s.host, s.port)
}

// getAuth selects an AUTH mechanism supported by both the client and the
// server. ext is the list advertised in the server's EHLO response,
// e.g. "PLAIN LOGIN CRAM-MD5".
func (s Mail) getAuth(ext string) smtp.Auth {
	advertised := strings.Fields(strings.ToUpper(ext))

	for _, mechanism := range []string{"PLAIN", "LOGIN", "CRAM-MD5"} {
		for _, supported := range advertised {
			if supported != mechanism {
				continue
			}
			switch mechanism {
			case "PLAIN":
				return smtp.PlainAuth("", s.username, s.password, s.host)
			case "LOGIN":
				return &loginAuth{username: s.username, password: s.password}
			case "CRAM-MD5":
				return &cramMD5Auth{auth: smtp.CRAMMD5Auth(s.username, s.password)}
			}
		}
	}

	// Fall back to PLAIN when the server advertises none of the mechanisms
	// above, as earlier versions always used PLAIN.
	return smtp.PlainAuth("", s.username, s.password, s.host)
}

// cramMD5Auth implements AUTH CRAM-MD5 and, like smtp.PlainAuth and loginAuth,
// refuses to authenticate on an unencrypted connection to a remote host.
type cramMD5Auth struct {
	auth smtp.Auth
}

func (a *cramMD5Auth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS && !isLocalhost(server.Name) {
		return "", nil, errors.New("unencrypted connection")
	}
	return a.auth.Start(server)
}

func (a *cramMD5Auth) Next(fromServer []byte, more bool) ([]byte, error) {
	return a.auth.Next(fromServer, more)
}

// loginAuth implements the AUTH LOGIN mechanism. The username and password are
// sent base64-encoded in response to the server's prompts.
type loginAuth struct {
	username string
	password string
	step     int
}

func (a *loginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS && !isLocalhost(server.Name) {
		return "", nil, errors.New("unencrypted connection")
	}
	return "LOGIN", nil, nil
}

func (a *loginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	a.step++
	switch a.step {
	case 1:
		return []byte(a.username), nil
	case 2:
		return []byte(a.password), nil
	default:
		return nil, fmt.Errorf("smtp: unexpected LOGIN challenge: %s", fromServer)
	}
}

// isLocalhost reports whether the server name refers to the local machine,
// matching net/smtp's PlainAuth behavior.
func isLocalhost(name string) bool {
	return name == "localhost" || name == "127.0.0.1" || name == "::1"
}

func (s Mail) buildBody(title string, message string) string {
	headers := make(map[string]string)
	headers["From"] = s.from
	headers["To"] = strings.Join(s.to, ",")
	headers["Subject"] = title
	headers["Content-Type"] = `text/plain; charset="utf-8"`
	headers["Content-Transfer-Encoding"] = "base64"

	// Sort headers by key
	var keys []string
	for k := range headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	headerTexts := []string{}

	for _, k := range keys {
		headerTexts = append(headerTexts, fmt.Sprintf("%s: %s", k, headers[k]))
	}

	return fmt.Sprintf("%s\n%s", strings.Join(headerTexts, "\n"), base64.StdEncoding.EncodeToString([]byte(message)))
}

func (s *Mail) notify(title string, message string) error {
	return s.send([]byte(s.buildBody(title, message)))
}

func (s *Mail) send(msg []byte) error {
	var conn net.Conn
	var err error
	if s.tls {
		conn, err = tls.Dial("tcp", s.getAddr(), &tls.Config{ServerName: s.host})
	} else {
		conn, err = net.Dial("tcp", s.getAddr())
	}
	if err != nil {
		return err
	}
	defer conn.Close()

	client, err := smtp.NewClient(conn, s.host)
	if err != nil {
		return err
	}

	if !s.tls {
		// Upgrade to TLS when the server supports STARTTLS, like smtp.SendMail.
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err = client.StartTLS(&tls.Config{ServerName: s.host}); err != nil {
				return err
			}
		}
	}

	if len(s.password) > 0 {
		ok, ext := client.Extension("AUTH")
		if !ok {
			return errors.New("smtp: server doesn't support AUTH")
		}
		if err = client.Auth(s.getAuth(ext)); err != nil {
			return err
		}
	}

	if err = client.Mail(s.from); err != nil {
		return err
	}
	for _, addr := range s.to {
		if err = client.Rcpt(addr); err != nil {
			return err
		}
	}

	w, err := client.Data()
	if err != nil {
		return err
	}
	if _, err = w.Write(msg); err != nil {
		w.Close()
		return err
	}
	if err = w.Close(); err != nil {
		return err
	}

	return client.Quit()
}
