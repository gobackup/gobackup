package notifier

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gobackup/gobackup/config"
	"github.com/spf13/viper"
)

type wxPusherTransport func(*http.Request) (*http.Response, error)

func (f wxPusherTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	return f(r)
}

func mockWxPusher(t *testing.T, handler wxPusherTransport) {
	t.Helper()
	old := http.DefaultTransport
	http.DefaultTransport = handler
	t.Cleanup(func() { http.DefaultTransport = old })
}

func TestWxPusherDispatch(t *testing.T) {
	var messages []string
	mockWxPusher(t, func(r *http.Request) (*http.Response, error) {
		if r.Method != "POST" || r.URL.String() != "https://wxpusher.zjiecode.com/api/send/message/simple-push" || r.Header.Get("Content-Type") != "application/json" {
			t.Fatal("unexpected request")
		}
		if deadline, ok := r.Context().Deadline(); !ok || time.Until(deadline) > 10*time.Second {
			t.Fatal("expected bounded timeout")
		}
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if len(payload) != 3 || payload["spt"] != "SPT_demo-A_B" || payload["contentType"] != float64(1) {
			t.Fatal("unexpected payload")
		}
		messages = append(messages, payload["content"].(string))
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"code":1000,"success":true,"data":[{"code":1000}]}`))}, nil
	})

	v := viper.New()
	v.Set("spt", " SPT_demo-A_B ")
	model := config.ModelConfig{Name: "private-OK", Notifiers: map[string]config.SubConfig{
		"phone": {Type: "wxpusher", Viper: v},
	}}
	Success(model)
	v.Set("label", "夜间 1")
	v.Set("on_success", false)
	Success(model)
	Failure(model, "do not forward /private/file")
	v.Set("on_failure", false)
	Failure(model, "silent failure")
	if len(messages) != 2 || messages[0] != "GoBackup: backup completed." || messages[1] != "GoBackup (夜间 1): backup failed." {
		t.Fatal("unexpected event selection or private data in alert")
	}
}

func TestWxPusherInvalidConfig(t *testing.T) {
	mockWxPusher(t, func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid input must not send")
		return nil, nil
	})
	for _, spt := range []string{"", "SPT_", "SPT_1,SPT_2", "SPT_a\nSPT_b", "https://example.invalid/SPT_token"} {
		s := wxPusher{spt: spt, notifyType: notifyTypeFailure}
		if err := s.notify("", ""); err == nil || strings.Contains(err.Error(), "SPT_") {
			t.Fatal("unexpected token handling")
		}
	}
	for _, label := range []string{"SPT_example", "/private/path", strings.Repeat("备", 33)} {
		s := wxPusher{spt: "SPT_demo", label: label, notifyType: notifyTypeSuccess}
		if err := s.notify("", ""); err == nil || strings.Contains(err.Error(), label) {
			t.Fatal("invalid label handling")
		}
	}
	s := wxPusher{spt: "SPT_demo"}
	if err := s.notify("", ""); err == nil {
		t.Fatal("unknown outcome accepted")
	}
}

func TestWxPusherResult(t *testing.T) {
	const ok = `{"code":1000,"data":[{"code":1000,"success":true}]}`
	for _, tc := range []struct {
		name     string
		code     int
		body     string
		accepted bool
	}{
		{"accepted", 200, ok, true},
		{"network", 0, "", false},
		{"redirect", 307, ok, false},
		{"rate limit", 429, "SPT_demo", false},
		{"non-json", 200, "SPT_demo", false},
		{"trailing", 200, ok + "SPT_demo", false},
		{"oversized", 200, ok + strings.Repeat(" ", 65536), false},
		{"request", 200, `{"code":1001,"msg":"SPT_demo","data":[{"code":1000}]}`, false},
		{"rejected", 200, `{"code":1000,"success":false,"data":[{"code":1000}]}`, false},
		{"missing", 200, `{"code":1000}`, false},
		{"empty", 200, `{"code":1000,"data":[]}`, false},
		{"multiple", 200, `{"code":1000,"data":[{"code":1000},{"code":1000}]}`, false},
		{"recipient", 200, `{"code":1000,"data":[{"code":1001,"status":"SPT_demo"}]}`, false},
		{"invalid flag", 200, `{"code":1000,"data":[{"code":1000,"success":null}]}`, false},
		{"recipient rejected", 200, `{"code":1000,"data":[{"code":1000,"success":false}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			mockWxPusher(t, func(*http.Request) (*http.Response, error) {
				calls++
				if tc.code == 0 {
					return nil, errors.New("SPT_demo")
				}
				return &http.Response{StatusCode: tc.code, Header: http.Header{"Location": {"https://example.invalid/"}}, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			s := wxPusher{spt: "SPT_demo", notifyType: notifyTypeFailure}
			err := s.notify("", "")
			if calls != 1 || (err == nil) != tc.accepted || (err != nil && strings.Contains(err.Error(), "SPT_demo")) {
				t.Fatal("incorrect result, retry or token exposure")
			}
		})
	}
}
