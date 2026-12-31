package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Im-Sage/cloudtask-go/internal/cache"
	"github.com/Im-Sage/cloudtask-go/internal/metrics"
	"github.com/Im-Sage/cloudtask-go/internal/model"
	"github.com/Im-Sage/cloudtask-go/internal/repository"
	"github.com/Im-Sage/cloudtask-go/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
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

func TestHTTPMetricsExcludedPaths(t *testing.T) {
	reg := metrics.NewRegistry()
	httpMetrics := metrics.NewHTTPMetrics(reg)
	pinger := newFakeDatabasePinger(t)
	pinger.pingFn = func(context.Context) error { return nil }
	router := NewRouterWithMetrics(newFakeTaskService(t), pinger, httpMetrics, discardLogger())
	RegisterMetrics(router, reg)

	for _, path := range []string{"/healthz", "/readyz", "/metrics"} {
		rec := performRequest(router, http.MethodGet, path, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", path, rec.Code)
		}
	}

	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("reg.Gather failed: %v", err)
	}
	for _, fam := range families {
		switch fam.GetName() {
		case "cloudtask_http_requests_total", "cloudtask_http_request_duration_seconds":
			if len(fam.GetMetric()) != 0 {
				t.Errorf("expected 0 series for %s, got %d", fam.GetName(), len(fam.GetMetric()))
			}
		}
	}
	if got := testutil.ToFloat64(httpMetrics.RequestsInFlight); got != 0 {
		t.Errorf("cloudtask_http_requests_in_flight = %v, want 0", got)
	}
}

func TestHTTPMetricsRouteNormalizationAndStatus(t *testing.T) {
	reg := metrics.NewRegistry()
	httpMetrics := metrics.NewHTTPMetrics(reg)
	fake := newFakeTaskService(t)
	fake.getTaskByIDFn = func(_ context.Context, id int64) (model.Task, error) {
		switch id {
		case 999:
			return model.Task{}, repository.ErrTaskNotFound
		case 888:
			return model.Task{}, repository.ErrRateLimited
		default:
			return model.Task{ID: id, Title: "ok"}, nil
		}
	}
	fake.changeStatusOptimisticFn = func(context.Context, int64, string, int64) (model.Task, error) {
		return model.Task{}, repository.ErrVersionConflict
	}

	router := NewRouterWithMetrics(fake, newFakeDatabasePinger(t), httpMetrics, discardLogger())
	RegisterMetrics(router, reg)

	cases := []struct {
		method     string
		target     string
		body       string
		wantStatus int
	}{
		{http.MethodGet, "/tasks/1", "", http.StatusOK},
		{http.MethodGet, "/tasks/2", "", http.StatusOK},
		{http.MethodGet, "/tasks/999", "", http.StatusNotFound},
		{http.MethodGet, "/tasks/888", "", http.StatusTooManyRequests},
		{http.MethodPatch, "/tasks/opm/1", `{"status":"completed","expected_version":1}`, http.StatusConflict},
		{http.MethodGet, "/random/a", "", http.StatusNotFound},
		{http.MethodGet, "/random/b", "", http.StatusNotFound},
	}

	for _, tc := range cases {
		rec := performRequest(router, tc.method, tc.target, tc.body)
		if rec.Code != tc.wantStatus {
			t.Fatalf("%s %s status = %d, want %d; body = %s", tc.method, tc.target, rec.Code, tc.wantStatus, rec.Body.String())
		}
	}

	wantCounters := []struct {
		method string
		route  string
		status string
		want   float64
	}{
		{http.MethodGet, "/tasks/:id", "200", 2},
		{http.MethodGet, "/tasks/:id", "404", 1},
		{http.MethodGet, "/tasks/:id", "429", 1},
		{http.MethodPatch, "/tasks/opm/:id", "409", 1},
		{http.MethodGet, metrics.RouteUnmatched, "404", 2},
	}
	for _, wc := range wantCounters {
		got := testutil.ToFloat64(httpMetrics.RequestsTotal.WithLabelValues(wc.method, wc.route, wc.status))
		if got != wc.want {
			t.Errorf("requests_total{method=%q,route=%q,status=%q} = %v, want %v", wc.method, wc.route, wc.status, got, wc.want)
		}
	}

	recMetrics := performRequest(router, http.MethodGet, "/metrics", "")
	if recMetrics.Code != http.StatusOK {
		t.Fatalf("GET /metrics status = %d, want 200", recMetrics.Code)
	}
	body := recMetrics.Body.String()
	for _, want := range []string{`route="/tasks/:id"`, `route="unmatched"`} {
		if !strings.Contains(body, want) {
			t.Errorf("expected /metrics body to contain %s", want)
		}
	}
	for _, forbidden := range []string{`"/tasks/1"`, `"/tasks/2"`, `"/tasks/999"`, `"/tasks/888"`, `"/random/a"`, `"/random/b"`} {
		if strings.Contains(body, forbidden) {
			t.Errorf("expected /metrics body NOT to contain raw path %s", forbidden)
		}
	}

	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("reg.Gather failed: %v", err)
	}
	var foundDuration bool
	for _, fam := range families {
		if fam.GetName() != "cloudtask_http_request_duration_seconds" {
			continue
		}
		foundDuration = true
		var foundGetTasks bool
		for _, m := range fam.GetMetric() {
			var method, route string
			for _, lp := range m.GetLabel() {
				switch lp.GetName() {
				case "method":
					method = lp.GetValue()
				case "route":
					route = lp.GetValue()
				}
			}
			if method == http.MethodGet && route == "/tasks/:id" {
				foundGetTasks = true
				h := m.GetHistogram()
				if got := h.GetSampleCount(); got != 4 {
					t.Errorf("GET /tasks/:id histogram sample count = %d, want 4", got)
				}
				buckets := h.GetBucket()
				if len(buckets) != len(metrics.HTTPDurationBuckets) {
					t.Fatalf("bucket count = %d, want %d", len(buckets), len(metrics.HTTPDurationBuckets))
				}
				for i, wantBound := range metrics.HTTPDurationBuckets {
					if buckets[i].GetUpperBound() != wantBound {
						t.Errorf("bucket[%d] upper bound = %v, want %v", i, buckets[i].GetUpperBound(), wantBound)
					}
				}
			}
		}
		if !foundGetTasks {
			t.Errorf("missing histogram series for GET /tasks/:id")
		}
	}
	if !foundDuration {
		t.Fatalf("missing cloudtask_http_request_duration_seconds metric family")
	}

	if got := testutil.ToFloat64(httpMetrics.RequestsInFlight); got != 0 {
		t.Errorf("cloudtask_http_requests_in_flight = %v, want 0", got)
	}
}

func TestHTTPMetricsInFlightAndPanicRecovery(t *testing.T) {
	reg := metrics.NewRegistry()
	httpMetrics := metrics.NewHTTPMetrics(reg)
	router := NewRouterWithMetrics(newFakeTaskService(t), newFakeDatabasePinger(t), httpMetrics, discardLogger())

	entered := make(chan struct{})
	release := make(chan struct{})
	router.GET("/slow/:id", func(c *gin.Context) {
		close(entered)
		<-release
		c.Status(http.StatusOK)
	})
	router.POST("/panic/:id", func(c *gin.Context) {
		panic("boom")
	})

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- performRequest(router, http.MethodGet, "/slow/1", "")
	}()

	<-entered
	if got := testutil.ToFloat64(httpMetrics.RequestsInFlight); got != 1 {
		t.Errorf("cloudtask_http_requests_in_flight during request = %v, want 1", got)
	}

	close(release)
	rec := <-done
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /slow/1 status = %d, want 200", rec.Code)
	}
	if got := testutil.ToFloat64(httpMetrics.RequestsInFlight); got != 0 {
		t.Errorf("cloudtask_http_requests_in_flight after request = %v, want 0", got)
	}

	panicRec := performRequest(router, http.MethodPost, "/panic/123", "")
	if panicRec.Code != http.StatusInternalServerError {
		t.Fatalf("POST /panic/123 status = %d, want 500", panicRec.Code)
	}
	if got := testutil.ToFloat64(httpMetrics.RequestsTotal.WithLabelValues(http.MethodPost, "/panic/:id", "500")); got != 1 {
		t.Errorf("panic counter = %v, want 1", got)
	}
	if got := testutil.ToFloat64(httpMetrics.RequestsInFlight); got != 0 {
		t.Errorf("cloudtask_http_requests_in_flight after panic = %v, want 0", got)
	}
}

type stubStoreForMetrics struct{}

func (stubStoreForMetrics) CreateTask(context.Context, string, string) (model.Task, error) {
	return model.Task{}, nil
}
func (stubStoreForMetrics) GetTaskByID(_ context.Context, id int64) (model.Task, error) {
	return model.Task{ID: id, Title: "task"}, nil
}
func (stubStoreForMetrics) GetAllTasks(context.Context, int, int, string) ([]model.Task, error) {
	return nil, nil
}
func (stubStoreForMetrics) UpdateTask(context.Context, int64, string, string) (model.Task, error) {
	return model.Task{}, nil
}
func (stubStoreForMetrics) DeleteTask(context.Context, int64) error { return nil }
func (stubStoreForMetrics) ChangeStatus(context.Context, int64, string) error {
	return nil
}
func (stubStoreForMetrics) ChangeStatusOptimistic(context.Context, int64, string, int64) (model.Task, error) {
	return model.Task{}, nil
}

type stubCacheForMetrics struct{}

func (stubCacheForMetrics) GetResult(context.Context, int64) (cache.TaskCacheResult, error) {
	return cache.TaskCacheResult{Hit: false}, nil
}
func (stubCacheForMetrics) BeginFill(context.Context, int64) (string, error) {
	return "loading:test", nil
}
func (stubCacheForMetrics) FinishFill(context.Context, int64, string, *model.Task) (bool, error) {
	return true, nil
}
func (stubCacheForMetrics) DeleteTask(context.Context, int64) error { return nil }

func TestAllCustomMetricsExposed(t *testing.T) {
	reg := metrics.NewRegistry()
	httpMetrics := metrics.NewHTTPMetrics(reg)
	serviceMetrics := metrics.NewServiceMetrics(reg)
	taskSvc := service.NewTaskServiceWithMetrics(stubStoreForMetrics{}, stubCacheForMetrics{}, nil, serviceMetrics, discardLogger())
	router := NewRouterWithMetrics(taskSvc, newFakeDatabasePinger(t), httpMetrics, discardLogger())
	RegisterMetrics(router, reg)

	if rec := performRequest(router, http.MethodGet, "/tasks/1", ""); rec.Code != http.StatusOK {
		t.Fatalf("GET /tasks/1 status = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}

	rec := performRequest(router, http.MethodGet, "/metrics", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /metrics status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()

	expectedMetrics := []string{
		"cloudtask_http_requests_total",
		"cloudtask_http_request_duration_seconds",
		"cloudtask_http_requests_in_flight",
		"cloudtask_cache_requests_total",
		"cloudtask_cache_fill_total",
		"cloudtask_singleflight_calls_total",
		"cloudtask_db_load_slots_in_use",
		"cloudtask_rate_limit_rejected_total",
		"cloudtask_optimistic_lock_conflicts_total",
	}
	for _, name := range expectedMetrics {
		if !strings.Contains(body, name) {
			t.Errorf("expected /metrics body to contain %q", name)
		}
	}
}
