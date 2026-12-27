package web

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/gobackup/gobackup/config"
	"github.com/longbridgeapp/assert"
)

func init() {
	if err := config.Init("../gobackup_test.yml"); err != nil {
		panic(err.Error())
	}
}

func assertMatchJSON(t *testing.T, expected map[string]any, actual string) {
	t.Helper()

	expectedJSON, err := json.Marshal(expected)
	assert.NoError(t, err)
	assert.Equal(t, string(expectedJSON), actual)
}

func invokeHttp(method string, path string, headers map[string]string, data map[string]any) (statusCode int, body string) {
	r := setupRouter("master")
	w := httptest.NewRecorder()

	bodyBytes, err := json.Marshal(data)
	if err != nil {
		panic(err)
	}

	req, _ := http.NewRequest(method, path, bytes.NewBuffer(bodyBytes))
	for key := range headers {
		req.Header.Add(key, headers[key])
	}

	if len(data) > 0 {
		req.Header.Add("Content-Type", "application/json")
	}

	r.ServeHTTP(w, req)

	return w.Code, w.Body.String()
}

// username and password in gobackup_test.yml
var auth = map[string]string{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte("gobackup:123456"))}

func TestAPIStatus(t *testing.T) {
	code, body := invokeHttp("GET", "/status", nil, nil)

	assert.Equal(t, 200, code)
	assertMatchJSON(t, gin.H{"message": "GoBackup is running.", "version": "master"}, body)
}

func TestAPIGetModels(t *testing.T) {
	code, _ := invokeHttp("GET", "/api/config", auth, nil)

	assert.Equal(t, 200, code)
}

func TestAPIPostPeform(t *testing.T) {
	code, body := invokeHttp("POST", "/api/perform", auth, gin.H{"model": "test_model"})

	assert.Equal(t, 200, code)
	assertMatchJSON(t, gin.H{"message": "Backup: test_model performed in background."}, body)
}

func TestAPIBasicAuth(t *testing.T) {
	routes := [][2]string{
		{"GET", "/api/config"},
		{"GET", "/api/list?model=test_model"},
		{"GET", "/api/download?model=test_model&path=a"},
		{"POST", "/api/perform"},
		{"GET", "/api/log"},
	}
	for _, route := range routes {
		code, _ := invokeHttp(route[0], route[1], nil, nil)
		assert.Equal(t, 401, code, route[1])
	}

	// Health checks and Prometheus have no password
	for _, path := range []string{"/status", "/metrics"} {
		code, _ := invokeHttp("GET", path, nil, nil)
		assert.Equal(t, 200, code, path)
	}
}
