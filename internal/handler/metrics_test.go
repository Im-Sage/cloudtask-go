package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Im-Sage/cloudtask-go/internal/metrics"
	"github.com/prometheus/client_golang/prometheus"
)

// 基础连通性与内置采集器验证
func TestMetricsEndpoint(t *testing.T) {
	// TODO：创建 Router 和 Registry
	reg := metrics.NewRegistry()
	router := NewRouter(newFakeTaskService(t), newFakeDatabasePinger(t), discardLogger())

	// TODO：注册 Metrics 路由
	RegisterMetrics(router, reg)

	// TODO：使用 httptest 请求 GET /metrics
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	// TODO：断言 HTTP 200
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body = %s", rec.Code, http.StatusOK, rec.Body.String())
	}

	// TODO：断言响应包含 go_goroutines
	body := rec.Body.String()
	if !strings.Contains(body, "go_goroutines") {
		t.Errorf("expected /metrics response to contain %q, got:\n%s", "go_goroutines", body)
	}
}

func TestMetricsRegistryIsolation(t *testing.T) {
	// 1. 创建两个独立的 Registry 和 Router
	regA := metrics.NewRegistry()
	routerA := NewRouter(newFakeTaskService(t), newFakeDatabasePinger(t), discardLogger())
	RegisterMetrics(routerA, regA)

	regB := metrics.NewRegistry()
	routerB := NewRouter(newFakeTaskService(t), newFakeDatabasePinger(t), discardLogger())
	RegisterMetrics(routerB, regB)

	// 2. 仅向 Registry A 注册一个自定义测试指标
	const customMetricName = "cloudtask_test_isolation_total"
	testCounter := prometheus.NewCounter(prometheus.CounterOpts{
		Name: customMetricName,
		Help: "A test metric registered only in registry A.",
	})
	regA.MustRegister(testCounter)
	testCounter.Inc()

	// 3. 分别请求两个 Router 的 /metrics（也可以直接复用同包下的 performRequest 辅助函数）
	recA := performRequest(routerA, http.MethodGet, "/metrics", "")
	recB := performRequest(routerB, http.MethodGet, "/metrics", "")

	if recA.Code != http.StatusOK {
		t.Fatalf("routerA status = %d, want %d", recA.Code, http.StatusOK)
	}
	if recB.Code != http.StatusOK {
		t.Fatalf("routerB status = %d, want %d", recB.Code, http.StatusOK)
	}

	// 4. 断言 A 包含测试指标，B 不包含
	if !strings.Contains(recA.Body.String(), customMetricName) {
		t.Errorf("expected routerA /metrics to contain %q", customMetricName)
	}
	if strings.Contains(recB.Body.String(), customMetricName) {
		t.Errorf("expected routerB /metrics NOT to contain %q", customMetricName)
	}
}
