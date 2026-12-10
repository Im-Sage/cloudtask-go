package handler

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestRouterRequestLogging(t *testing.T) {
	var logs bytes.Buffer
	oldLogger := slog.Default()
	oldWriter, oldErrorWriter := gin.DefaultWriter, gin.DefaultErrorWriter
	t.Cleanup(func() {
		slog.SetDefault(oldLogger)
		gin.DefaultWriter, gin.DefaultErrorWriter = oldWriter, oldErrorWriter
	})
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	gin.DefaultWriter, gin.DefaultErrorWriter = &logs, &logs

	router := NewRouter(nil, nil)
	router.POST("/panic/:id", func(c *gin.Context) {
		panic(c.GetHeader("Authorization"))
	})

	t.Run("正常请求", func(t *testing.T) {
		logs.Reset()
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		if response.Code != http.StatusOK || logs.Len() != 0 {
			t.Fatalf("status = %d, logs = %q", response.Code, logs.String())
		}
	})

	t.Run("panic 恢复", func(t *testing.T) {
		logs.Reset()
		request := httptest.NewRequest(http.MethodPost, "/panic/123", strings.NewReader("private-body"))
		request.Header.Set("Authorization", "Bearer private-token")
		request.Header.Set("Cookie", "session=private-cookie")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", response.Code)
		}
		for _, secret := range []string{"private-token", "private-cookie", "private-body"} {
			if strings.Contains(logs.String(), secret) {
				t.Errorf("panic log contains %q", secret)
			}
		}

		var entry struct {
			Level  string
			Method string
			Route  string
			Stack  string
		}
		if err := json.Unmarshal(logs.Bytes(), &entry); err != nil {
			t.Fatalf("expected a single JSON log: %v", err)
		}
		if entry.Level != "ERROR" || entry.Method != "POST" || entry.Route != "/panic/:id" || entry.Stack == "" {
			t.Errorf("unexpected panic log: %+v", entry)
		}
	})
}
