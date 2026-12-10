package handler

import (
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"

	"github.com/Im-Sage/cloudtask-go/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

// 注册Http 路由

func NewRouter(taskService *service.TaskService, pool *pgxpool.Pool, loggers ...*slog.Logger) *gin.Engine {
	logger := slog.Default()
	if len(loggers) > 0 && loggers[0] != nil {
		logger = loggers[0]
	}
	recoveryLogger := logger.With("component", "router")
	router := gin.New()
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

	// router.GET("/tasks?limit=3&offset=0",taskHandler.GetAllTasks)

	router.GET("/tasks", taskHandler.GetAllTasks)

	router.DELETE("/tasks/:id", taskHandler.DeleteTask)

	router.PUT("/tasks/:id", taskHandler.UpdateTask)

	router.PATCH("/tasks/:id", taskHandler.ChangeStatus)

	router.PATCH("/tasks/opm/:id", taskHandler.ChangeStatusOptimistic)

	// router.GET("/tasks?limit=3&offset=0", taskHandler)

	return router
}
