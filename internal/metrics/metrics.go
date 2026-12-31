package metrics

import (
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

const (
	RouteUnmatched = "unmatched"

	CacheResultHit         = "hit"
	CacheResultNegativeHit = "negative_hit"
	CacheResultMiss        = "miss"
	CacheResultError       = "error"

	CacheFillFilled  = "filled"
	CacheFillAborted = "aborted"
	CacheFillSkipped = "skipped"
	CacheFillError   = "error"

	SingleflightResultLeader = "leader"
	SingleflightResultShared = "shared"

	RateLimitResourceTaskReadOrigin = "task_read_origin"

	OptimisticLockOpChangeStatus = "change_status"
)

// HTTPDurationBuckets aligns histogram buckets with k6 benchmark latency (sub-ms to 3s loadCtx timeout).
var HTTPDurationBuckets = []float64{
	0.0005, // 0.5ms
	0.001,  // 1ms
	0.0025, // 2.5ms
	0.005,  // 5ms
	0.01,   // 10ms
	0.025,  // 25ms
	0.05,   // 50ms
	0.1,    // 100ms
	0.25,   // 250ms
	0.5,    // 500ms
	1.0,    // 1s
	3.0,    // 3s
}

type HTTPMetrics struct {
	RequestsTotal    *prometheus.CounterVec
	RequestDuration  *prometheus.HistogramVec
	RequestsInFlight prometheus.Gauge
}

func NewHTTPMetrics(reg prometheus.Registerer) *HTTPMetrics {
	m := &HTTPMetrics{
		RequestsTotal: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "cloudtask_http_requests_total",
				Help: "Total number of HTTP requests processed, excluding probe and metrics endpoints.",
			},
			[]string{"method", "route", "status"},
		),
		RequestDuration: prometheus.NewHistogramVec(
			prometheus.HistogramOpts{
				Name:    "cloudtask_http_request_duration_seconds",
				Help:    "HTTP request latency distribution in seconds, excluding probe and metrics endpoints.",
				Buckets: append([]float64(nil), HTTPDurationBuckets...),
			},
			[]string{"method", "route"},
		),
		RequestsInFlight: prometheus.NewGauge(
			prometheus.GaugeOpts{
				Name: "cloudtask_http_requests_in_flight",
				Help: "Current number of in-flight HTTP requests, excluding probe and metrics endpoints.",
			},
		),
	}

	if reg != nil {
		reg.MustRegister(
			m.RequestsTotal,
			m.RequestDuration,
			m.RequestsInFlight,
		)
	}

	return m
}

func (m *HTTPMetrics) IncInFlight() {
	if m == nil {
		return
	}
	m.RequestsInFlight.Inc()
}

func (m *HTTPMetrics) DecInFlight() {
	if m == nil {
		return
	}
	m.RequestsInFlight.Dec()
}

func (m *HTTPMetrics) ObserveRequest(method, route string, status int, duration time.Duration) {
	if m == nil {
		return
	}
	if route == "" {
		route = RouteUnmatched
	}
	m.RequestsTotal.WithLabelValues(method, route, strconv.Itoa(status)).Inc()
	m.RequestDuration.WithLabelValues(method, route).Observe(duration.Seconds())
}

type ServiceMetrics struct {
	CacheRequestsTotal           *prometheus.CounterVec
	CacheFillTotal               *prometheus.CounterVec
	SingleflightCallsTotal       *prometheus.CounterVec
	DBLoadSlotsInUse             prometheus.Gauge
	RateLimitRejectedTotal       *prometheus.CounterVec
	OptimisticLockConflictsTotal *prometheus.CounterVec
}

func NewServiceMetrics(reg prometheus.Registerer) *ServiceMetrics {
	m := &ServiceMetrics{
		CacheRequestsTotal: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "cloudtask_cache_requests_total",
				Help: "Total number of primary task cache read attempts by result.",
			},
			[]string{"result"},
		),
		CacheFillTotal: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "cloudtask_cache_fill_total",
				Help: "Total number of cache fill token outcomes by result.",
			},
			[]string{"result"},
		),
		SingleflightCallsTotal: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "cloudtask_singleflight_calls_total",
				Help: "Total number of singleflight task load calls split into leader and shared.",
			},
			[]string{"result"},
		),
		DBLoadSlotsInUse: prometheus.NewGauge(
			prometheus.GaugeOpts{
				Name: "cloudtask_db_load_slots_in_use",
				Help: "Current number of DB origin load concurrency semaphore slots in use.",
			},
		),
		RateLimitRejectedTotal: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "cloudtask_rate_limit_rejected_total",
				Help: "Total number of origin load requests rejected by the token bucket rate limiter.",
			},
			[]string{"resource"},
		),
		OptimisticLockConflictsTotal: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "cloudtask_optimistic_lock_conflicts_total",
				Help: "Total number of optimistic locking version conflicts by operation.",
			},
			[]string{"operation"},
		),
	}

	// Pre-initialize known enum label series so rate()/increase() observe the first 0 -> 1 transition.
	for _, result := range []string{
		CacheResultHit,
		CacheResultNegativeHit,
		CacheResultMiss,
		CacheResultError,
	} {
		m.CacheRequestsTotal.WithLabelValues(result).Add(0)
	}
	for _, result := range []string{
		CacheFillFilled,
		CacheFillAborted,
		CacheFillSkipped,
		CacheFillError,
	} {
		m.CacheFillTotal.WithLabelValues(result).Add(0)
	}
	for _, result := range []string{
		SingleflightResultLeader,
		SingleflightResultShared,
	} {
		m.SingleflightCallsTotal.WithLabelValues(result).Add(0)
	}
	m.RateLimitRejectedTotal.WithLabelValues(RateLimitResourceTaskReadOrigin).Add(0)
	m.OptimisticLockConflictsTotal.WithLabelValues(OptimisticLockOpChangeStatus).Add(0)

	if reg != nil {
		reg.MustRegister(
			m.CacheRequestsTotal,
			m.CacheFillTotal,
			m.SingleflightCallsTotal,
			m.DBLoadSlotsInUse,
			m.RateLimitRejectedTotal,
			m.OptimisticLockConflictsTotal,
		)
	}

	return m
}

func (m *ServiceMetrics) RecordCacheRequest(result string) {
	if m == nil {
		return
	}
	m.CacheRequestsTotal.WithLabelValues(result).Inc()
}

func (m *ServiceMetrics) RecordCacheFill(result string) {
	if m == nil {
		return
	}
	m.CacheFillTotal.WithLabelValues(result).Inc()
}

func (m *ServiceMetrics) RecordSingleflightCall(result string) {
	if m == nil {
		return
	}
	m.SingleflightCallsTotal.WithLabelValues(result).Inc()
}

func (m *ServiceMetrics) IncDBLoadSlot() {
	if m == nil {
		return
	}
	m.DBLoadSlotsInUse.Inc()
}

func (m *ServiceMetrics) DecDBLoadSlot() {
	if m == nil {
		return
	}
	m.DBLoadSlotsInUse.Dec()
}

func (m *ServiceMetrics) RecordRateLimitRejected(resource string) {
	if m == nil {
		return
	}
	m.RateLimitRejectedTotal.WithLabelValues(resource).Inc()
}

func (m *ServiceMetrics) RecordOptimisticLockConflict(operation string) {
	if m == nil {
		return
	}
	m.OptimisticLockConflictsTotal.WithLabelValues(operation).Inc()
}
