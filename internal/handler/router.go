package handler

import (
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"

	"github.com/Im-Sage/cloudtask-go/internal/metrics"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// 把Prometheus指标暴露成 /metrics接口，挂载到Gin路由上。
func RegisterMetrics(
	router *gin.Engine,
	gatherer prometheus.Gatherer,
) {
	if router == nil || gatherer == nil {
		return
	}

	// TODO 1：根据 gatherer 创建 HTTP Handler
	metricsHandler := promhttp.HandlerFor(gatherer, promhttp.HandlerOpts{})
	// TODO 2：将 Handler 注册到 GET /metrics
	router.GET("/metrics", gin.WrapH(metricsHandler))
}

// 注册Http 路由
func NewRouter(taskService taskService, pool databasePinger, loggers ...*slog.Logger) *gin.Engine {
	return NewRouterWithMetrics(taskService, pool, nil, loggers...)
}

// NewRouterWithMetrics 注册 Http 路由并在最外层挂载 HTTP 指标中间件。
func NewRouterWithMetrics(
	taskService taskService,
	pool databasePinger,
	httpMetrics *metrics.HTTPMetrics,
	loggers ...*slog.Logger,
) *gin.Engine {
	logger := slog.Default()
	if len(loggers) > 0 && loggers[0] != nil {
		logger = loggers[0]
	}
	recoveryLogger := logger.With("component", "router")
	router := gin.New()
	router.Use(MetricsMiddleware(httpMetrics))
	router.Use(gin.CustomRecoveryWithWriter(nil, func(c *gin.Context, recovered any) {
		// Panic 值可能包含请求数据，只记录它的类型。
		recoveryLogger.ErrorContext(c.Request.Context(), "HTTP 请求发生 panic",
			"method", c.Request.Method,
			"route", c.FullPath(),
			"panic_type", fmt.Sprintf("%T", recovered),
			"stack", string(debug.Stack()))
		c.AbortWithStatus(http.StatusInternalServerError)
	}))
	taskHandler := NewTaskHandler(taskService, logger)

	healthHandler := NewHealthHandler(pool)

	router.GET("/healthz", healthHandler.healthzSys)

	router.GET("/readyz", healthHandler.readySys)

	router.POST("/tasks", taskHandler.CreateTask)

	router.GET("/tasks/:id", taskHandler.GetTaskByID)
	router.GET("/tasks", taskHandler.GetAllTasks)

	router.DELETE("/tasks/:id", taskHandler.DeleteTask)

	router.PUT("/tasks/:id", taskHandler.UpdateTask)

	router.PATCH("/tasks/:id", taskHandler.ChangeStatus)

	router.PATCH("/tasks/opm/:id", taskHandler.ChangeStatusOptimistic)

	return router
}
