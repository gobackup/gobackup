package notifier

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

var (
	wxPusherToken = regexp.MustCompile(`^SPT_[A-Za-z0-9_-]+$`)
	wxPusherLabel = regexp.MustCompile(`^[\p{L}\p{N} -]{1,32}$`)
)

type wxPusher struct {
	spt, label string
	notifyType int
}

func newWxPusher(base *Base, notifyType int) *wxPusher {
	return &wxPusher{
		spt:        strings.TrimSpace(base.viper.GetString("spt")),
		label:      strings.TrimSpace(base.viper.GetString("label")),
		notifyType: notifyType,
	}
}

type wxPusherStatus struct {
	Code    int             `json:"code"`
	Success json.RawMessage `json:"success"`
}

func (s wxPusherStatus) accepted() bool {
	return s.Code == 1000 && (s.Success == nil || string(s.Success) == "true")
}

// Use the dispatcher's outcome. The formatted title and message can contain
// private model names, paths, command output or credentials.
func (s *wxPusher) notify(_, _ string) error {
	if !wxPusherToken.MatchString(s.spt) {
		return errors.New("wxpusher: a single Simple Push Token (spt) is required")
	}
	content := "GoBackup"
	if s.label != "" {
		if !wxPusherLabel.MatchString(s.label) {
			return errors.New("wxpusher: invalid label")
		}
		content += " (" + s.label + ")"
	}
	switch s.notifyType {
	case notifyTypeSuccess:
		content += ": backup completed."
	case notifyTypeFailure:
		content += ": backup failed."
	default:
		return errors.New("wxpusher: unknown backup outcome")
	}
	body, err := json.Marshal(map[string]any{"spt": s.spt, "content": content, "contentType": 1})
	if err != nil {
		return errors.New("wxpusher: cannot encode notification")
	}
	client := &http.Client{
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Post("https://wxpusher.zjiecode.com/api/send/message/simple-push", "application/json", bytes.NewReader(body))
	if err != nil {
		return errors.New("wxpusher: request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("wxpusher: HTTP %d", resp.StatusCode)
	}

	// Responses can echo the SPT. Never include the raw body in log errors.
	const maxSize = 64 << 10
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSize+1))
	var result struct {
		wxPusherStatus
		Data []wxPusherStatus `json:"data"`
	}
	if err != nil || len(raw) > maxSize || json.Unmarshal(raw, &result) != nil {
		return errors.New("wxpusher: invalid response")
	}
	if !result.accepted() || len(result.Data) != 1 || !result.Data[0].accepted() {
		return errors.New("wxpusher: notification not accepted")
	}
	return nil
}
