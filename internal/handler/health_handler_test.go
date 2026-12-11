package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"
)

func TestHealthzEndpoint(t *testing.T) {
	pinger := newFakeDatabasePinger(t)
	router := NewRouter(newFakeTaskService(t), pinger, discardLogger())

	rec := performRequest(router, http.MethodGet, "/healthz", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body = %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	assertJSONContentType(t, rec)

	var resp map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal /healthz response failed: %v", err)
	}
	if resp["status"] != "ok" {
		t.Errorf("status field = %q, want %q", resp["status"], "ok")
	}
	if len(pinger.calls) != 0 {
		t.Errorf("Ping calls = %d, want 0", len(pinger.calls))
	}
}

func TestReadyzEndpoint(t *testing.T) {
	tests := []struct {
		name       string
		pingErr    error
		wantCode   int
		wantStatus string
	}{
		{
			name:       "数据库可用返回200和ready",
			pingErr:    nil,
			wantCode:   http.StatusOK,
			wantStatus: "ready",
		},
		{
			name:       "数据库返回普通错误返回503和not_ready",
			pingErr:    errors.New("connection refused"),
			wantCode:   http.StatusServiceUnavailable,
			wantStatus: "not_ready",
		},
		{
			name:       "数据库返回超时错误返回503和not_ready",
			pingErr:    context.DeadlineExceeded,
			wantCode:   http.StatusServiceUnavailable,
			wantStatus: "not_ready",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pinger := newFakeDatabasePinger(t)
			var remaining time.Duration
			pinger.pingFn = func(ctx context.Context) error {
				if deadline, ok := ctx.Deadline(); ok {
					remaining = time.Until(deadline)
				}
				return tt.pingErr
			}

			router := NewRouter(newFakeTaskService(t), pinger, discardLogger())
			rec := performRequest(router, http.MethodGet, "/readyz", "")
			if rec.Code != tt.wantCode {
				t.Fatalf("status = %d, want %d; body = %s", rec.Code, tt.wantCode, rec.Body.String())
			}
			assertJSONContentType(t, rec)

			var resp map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("unmarshal /readyz response failed: %v", err)
			}
			if resp["status"] != tt.wantStatus {
				t.Errorf("status field = %q, want %q", resp["status"], tt.wantStatus)
			}

			if len(pinger.calls) != 1 {
				t.Fatalf("Ping calls = %d, want 1", len(pinger.calls))
			}
			if !pinger.calls[0].hasDeadline {
				t.Errorf("expected Ping context to have a deadline")
			}
			if remaining <= 0 || remaining > time.Second {
				t.Errorf("expected Ping context remaining timeout in (0, 1s], got %v", remaining)
			}
		})
	}
}
