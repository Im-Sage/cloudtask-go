package app

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/Im-Sage/cloudtask-go/internal/cache"
	"github.com/Im-Sage/cloudtask-go/internal/config"
	"github.com/Im-Sage/cloudtask-go/internal/database"
	"github.com/Im-Sage/cloudtask-go/internal/handler"
	"github.com/Im-Sage/cloudtask-go/internal/metrics"
	"github.com/Im-Sage/cloudtask-go/internal/repository"
	"github.com/Im-Sage/cloudtask-go/internal/service"
	"github.com/redis/go-redis/v9"
)

// 初始化连接池、配置路由、启动HTTP服务
func Run(logger *slog.Logger) error {
	if logger == nil {
		logger = slog.Default()
	}
	appLogger := logger.With("component", "app")

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("加载配置失败：%w", err)
	}
	ctx, cancel := context.WithTimeout(
		context.Background(),
		cfg.StartupTimeout)
	defer cancel()
	pool, err := database.NewDBPool(ctx, cfg.Postgres) // 先把连接池初始化好
	if err != nil {
		return fmt.Errorf("数据库加载或连接失败：%w", err)
	}

	defer pool.Close() // 连接池成功创建，关闭应该由调用方负责
	appLogger.InfoContext(ctx, "数据库连接池初始化成功")

	// 初始化redis连接
	rdb := redis.NewClient(&redis.Options{
		Addr:     cfg.Redis.Addr,
		Username: cfg.Redis.Username,
		Password: cfg.Redis.Password,
		DB:       cfg.Redis.DB,
	})
	defer rdb.Close()

	redisCtx, redisCancel := context.WithTimeout(
		ctx,
		cfg.Redis.PingTimeout)
	defer redisCancel()

	err = rdb.Ping(redisCtx).Err()
	if err != nil {
		appLogger.WarnContext(redisCtx, "Redis 服务不可用，继续使用数据库",
			"error", err)
	}

	reg := metrics.NewRegistry()
	httpMetrics := metrics.NewHTTPMetrics(reg)
	serviceMetrics := metrics.NewServiceMetrics(reg)

	taskRepository := repository.NewTaskRepository(pool)
	taskCache := cache.NewTaskCache(rdb)
	// 多副本环境暂时禁用 Bloom，避免过滤器同步和跨存储一致性问题导致误拦截。
	taskService := service.NewTaskServiceWithMetrics(taskRepository, taskCache, nil, serviceMetrics, logger)

	router := handler.NewRouterWithMetrics(taskService, pool, httpMetrics, logger)

	handler.RegisterMetrics(router, reg)

	appLogger.Info("准备启动 HTTP 服务", "addr", cfg.HTTP.Addr)
	return runServer(appLogger, cfg, router)
}
