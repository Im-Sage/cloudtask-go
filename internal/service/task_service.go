package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Im-Sage/cloudtask-go/internal/cache"
	"github.com/Im-Sage/cloudtask-go/internal/metrics"
	"github.com/Im-Sage/cloudtask-go/internal/model"
	"github.com/Im-Sage/cloudtask-go/internal/repository"
	"golang.org/x/sync/singleflight"
	"golang.org/x/time/rate"
)

// 业务规则、事务用例

type taskStore interface {
	CreateTask(ctx context.Context, title, description string) (model.Task, error)
	GetTaskByID(ctx context.Context, id int64) (model.Task, error)
	GetAllTasks(ctx context.Context, limit, offset int, status string) ([]model.Task, error)
	UpdateTask(ctx context.Context, id int64, title, status string) (model.Task, error)
	DeleteTask(ctx context.Context, id int64) error
	ChangeStatus(ctx context.Context, id int64, newStatus string) error
	ChangeStatusOptimistic(ctx context.Context, id int64, newStatus string, expectedVersion int64) (model.Task, error)
}

type taskCache interface {
	GetResult(ctx context.Context, id int64) (cache.TaskCacheResult, error)
	BeginFill(ctx context.Context, id int64) (string, error)
	FinishFill(ctx context.Context, id int64, token string, task *model.Task) (bool, error)
	DeleteTask(ctx context.Context, id int64) error
}

type TaskService struct {
	taskRepository taskStore
	taskCache      taskCache
	taskBloom      *cache.TaskBloom
	metrics        *metrics.ServiceMetrics
	logger         *slog.Logger
	loadGroup      singleflight.Group
	// 这里使用信号量限制同时执行的数量,必须作为共享变量，要不然每个请求都将构建一个管道
	slots   chan struct{}
	limiter *rate.Limiter
}

func NewTaskService(
	taskRepository taskStore,
	taskCache taskCache,
	taskBloom *cache.TaskBloom,
	loggers ...*slog.Logger,
) *TaskService {
	return NewTaskServiceWithMetrics(taskRepository, taskCache, taskBloom, nil, loggers...)
}

func NewTaskServiceWithMetrics(
	taskRepository taskStore,
	tc taskCache,
	taskBloom *cache.TaskBloom,
	serviceMetrics *metrics.ServiceMetrics,
	loggers ...*slog.Logger,
) *TaskService {
	if concrete, ok := tc.(*cache.TaskCache); ok && concrete == nil {
		tc = nil
	}
	logger := slog.Default()
	if len(loggers) > 0 && loggers[0] != nil {
		logger = loggers[0]
	}
	return &TaskService{
		taskRepository: taskRepository,
		taskCache:      tc,
		taskBloom:      taskBloom,
		metrics:        serviceMetrics,
		logger:         logger.With("component", "service"),
		slots:          make(chan struct{}, 10),
		limiter:        rate.NewLimiter(rate.Limit(10), 5),
	}
}

var ErrInvalidTitle = errors.New("invalid title")
var ErrInvalidDescription = errors.New("invalid description")
var ErrInvalidStatus = errors.New("invalid status (should be 'pending' or 'in_progress' or 'completed')")

func (s *TaskService) CreateTask(
	ctx context.Context,
	title string,
	description string,
) (model.Task, error) {
	if strings.TrimSpace(title) == "" {
		return model.Task{}, ErrInvalidTitle
	}
	task, err := s.taskRepository.CreateTask(ctx, title, description)
	if err != nil {
		return model.Task{}, err
	}
	if s.taskBloom != nil {
		// 插入成功时把新建任务加入过滤器
		if err := s.taskBloom.Add(ctx, task.ID); err != nil {
			s.logger.WarnContext(ctx, "写入布隆过滤器失败", "task_id", task.ID, "error", err)
		}
	}
	// 创建任务成功之后，如果之前存在旧的空值缓存，删除之前空缓存
	if s.taskCache != nil {
		invaliddateCtx, cancel := context.WithTimeout(
			context.WithoutCancel(ctx), 100*time.Millisecond,
		)
		defer cancel()

		if err := s.taskCache.DeleteTask(invaliddateCtx, task.ID); err != nil {
			s.logger.WarnContext(invaliddateCtx, "删除任务缓存失败", "operation", "create_task", "task_id", task.ID, "error", err)
		}
	}

	return task, nil
}

func (s *TaskService) GetTaskByID(
	ctx context.Context,
	id int64,
) (model.Task, error) {
	// 布隆过滤器不一定可用
	if s.taskBloom != nil {
		// 首先使用布隆过滤器判断id是否一定不存在
		exists, err := s.taskBloom.MayContain(ctx, id)
		if exists == false && err == nil && s.taskBloom.Trusted() {
			// id必不存在，直接返回
			return model.Task{}, repository.ErrTaskNotFound
		}
		if err != nil {
			s.logger.WarnContext(ctx, "查询布隆过滤器失败", "task_id", id, "error", err)
		}
	}
	cacheCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if s.taskCache != nil {
		cacheResult, err := s.taskCache.GetResult(cacheCtx, id)
		if err != nil {
			s.metrics.RecordCacheRequest(metrics.CacheResultError)
			// redis连接对象存在，但本次缓存操作失败
			s.logger.WarnContext(cacheCtx, "读取任务缓存失败", "task_id", id, "error", err)
		} else if cacheResult.Hit {
			// 空值缓存时，exits为false，若不对exits作判断，则当成查询成功，会返回200和空任务
			if !cacheResult.Exists {
				s.metrics.RecordCacheRequest(metrics.CacheResultNegativeHit)
				return model.Task{}, repository.ErrTaskNotFound
			}
			s.metrics.RecordCacheRequest(metrics.CacheResultHit)
			return cacheResult.Task, nil
		} else {
			s.metrics.RecordCacheRequest(metrics.CacheResultMiss)
		}
	}

	if err := ctx.Err(); err != nil {
		return model.Task{}, err
	}

	// 未命中则准备开始回源
	// 使用singleflight解决缓存击穿问题，singleflight的顺序是先检查缓存再查数据库
	key := fmt.Sprintf("task:%d", id)
	var isLeader atomic.Bool
	resultCh := s.loadGroup.DoChan(key,
		// goroutine 执行匿名函数，直接返回resultCh
		func() (interface{}, error) {
			isLeader.Store(true)
			s.metrics.RecordSingleflightCall(metrics.SingleflightResultLeader)
			// 共享回源使用独立的生命周期
			loadCtx, cancel := context.WithTimeout(
				context.WithoutCancel(ctx),
				3*time.Second,
			)
			defer cancel()

			// 再次查询缓存
			if s.taskCache != nil {
				checkCtx, checkCancel := context.WithTimeout(loadCtx, 100*time.Millisecond)
				defer checkCancel()
				cacheResult, err := s.taskCache.GetResult(checkCtx, id)
				if err != nil {
					// redis连接对象存在，但本次缓存操作失败
					s.logger.WarnContext(checkCtx, "二次读取任务缓存失败", "task_id", id, "error", err)
				} else if cacheResult.Hit {
					// 空值缓存时，exits为false，若不对exits作判断，则当成查询成功，会返回200和空任务
					if !cacheResult.Exists {
						return model.Task{}, repository.ErrTaskNotFound
					}
					return cacheResult.Task, nil
				}
			}
			// 缓存依然没有命中，查询数据库

			// 使用令牌桶控制每秒的请求速率
			// 配合singleflight一起使用，100个并发请求只有一个进行回源
			// 在这里只进行一次回源，只占用一个信号量名额
			if !s.limiter.Allow() {
				s.metrics.RecordRateLimitRejected(metrics.RateLimitResourceTaskReadOrigin)
				return nil, repository.ErrRateLimited
			}

			// 使用信号量控制同时执行的请求数量
			// 往 slots 放一个空结构体，就是占一个回源名额；从 slots 取走一个，就是还一个名额。
			select {
			case s.slots <- struct{}{}: // 获取名额
				s.metrics.IncDBLoadSlot()
				// 等singleflight的回调退出时执行
				defer func() {
					<-s.slots
					s.metrics.DecDBLoadSlot()
				}()
				if err := loadCtx.Err(); err != nil { // 防止有空位和context超时 同时就绪的情况
					return nil, err
				}
			case <-loadCtx.Done():
				return nil, loadCtx.Err()
			}

			var token string
			if s.taskCache != nil {
				var cacheErr error
				// 先登记本次查询的令牌，如果此时有该任务的keytoken则为""
				token, cacheErr = s.taskCache.BeginFill(loadCtx, id)
				if cacheErr != nil {
					s.metrics.RecordCacheFill(metrics.CacheFillError)
					s.logger.WarnContext(loadCtx, "领取缓存回填令牌失败", "task_id", id, "error", cacheErr)
				} else if token == "" {
					s.metrics.RecordCacheFill(metrics.CacheFillSkipped)
				}
			}
			task, dbErr := s.taskRepository.GetTaskByID(loadCtx, id)
			if dbErr != nil && !errors.Is(dbErr, repository.ErrTaskNotFound) {
				return model.Task{}, dbErr
			}

			// 如果拿到了令牌，即使用BeginFill成功用SetNX占到了坑，当前请求拥有回填资格
			if token != "" {
				var cachedTask *model.Task
				if dbErr == nil {
					cachedTask = &task
				}
				written, cacheErr := s.taskCache.FinishFill(loadCtx, id, token, cachedTask)
				if cacheErr != nil {
					s.metrics.RecordCacheFill(metrics.CacheFillError)
					s.logger.WarnContext(loadCtx, "回填任务缓存失败", "task_id", id, "error", cacheErr)
				} else if written {
					s.metrics.RecordCacheFill(metrics.CacheFillFilled)
				} else {
					s.metrics.RecordCacheFill(metrics.CacheFillAborted)
				}
			}
			return task, dbErr
		})
	select {
	// 匿名函数Goroutine在后台执行 Dochan，如果此时A超时或者断开，Dochan由于有自己的loadCtx继续查库，但select会检查到ctx.Done()，A返回退出
	case <-ctx.Done():
		return model.Task{}, ctx.Err()

	case result := <-resultCh:
		if !isLeader.Load() {
			s.metrics.RecordSingleflightCall(metrics.SingleflightResultShared)
		}
		if err := ctx.Err(); err != nil {
			return model.Task{}, err
		}

		if result.Err != nil {
			return model.Task{}, result.Err
		}

		task, ok := result.Val.(model.Task)
		if !ok {
			return model.Task{}, fmt.Errorf(
				"singleflight 返回类型异常：%T",
				result.Val,
			)
		}

		return task, nil
	}
}

func (s *TaskService) GetAllTasks(
	ctx context.Context,
	limit int,
	offset int,
	status string) ([]model.Task, error) {
	return s.taskRepository.GetAllTasks(ctx, limit, offset, status)
}

func (s *TaskService) DeleteTask(ctx context.Context, id int64) error {
	// 同样的先删除数据库中的数据再删除缓存
	if err := s.taskRepository.DeleteTask(ctx, id); err != nil {
		return err
	}

	invalidateCtx, cancel := context.WithTimeout(
		context.WithoutCancel(ctx),
		100*time.Millisecond,
	)
	defer cancel()
	// 删除缓存
	if s.taskCache != nil {
		if err := s.taskCache.DeleteTask(invalidateCtx, id); err != nil {
			s.logger.WarnContext(invalidateCtx, "删除任务缓存失败", "operation", "delete_task", "task_id", id, "error", err)
		}
	}
	return nil
}

func (s *TaskService) UpdateTask(
	ctx context.Context,
	id int64,
	title string,
	status string) (model.Task, error) {
	if status != "pending" && status != "in_progress" && status != "completed" {
		return model.Task{}, ErrInvalidStatus
	}
	if strings.TrimSpace(title) == "" {
		return model.Task{}, ErrInvalidTitle
	}
	// 先写数据库，成功后删除缓存，让下一次读取重新从数据库加载。
	task, err := s.taskRepository.UpdateTask(ctx, id, title, status)
	// 数据库更新失败直接返回错误，不删除缓存
	if err != nil {
		return model.Task{}, err
	}

	invalidateCtx, cancel := context.WithTimeout(
		context.WithoutCancel(ctx),
		100*time.Millisecond,
	)
	defer cancel()

	// 数据库更新成功则删除当前缓存，首先要判断是否开启了缓存
	if s.taskCache != nil {
		if err := s.taskCache.DeleteTask(invalidateCtx, id); err != nil {
			s.logger.WarnContext(invalidateCtx, "删除任务缓存失败", "operation", "update_task", "task_id", id, "error", err)
		}
	}
	return task, nil
}

func (s *TaskService) ChangeStatus(ctx context.Context, id int64, newStatus string) error {
	if newStatus != "pending" && newStatus != "in_progress" && newStatus != "completed" {
		return ErrInvalidStatus
	}
	if err := s.taskRepository.ChangeStatus(ctx, id, newStatus); err != nil {
		return err
	}

	invalidateCtx, cancel := context.WithTimeout(
		context.WithoutCancel(ctx),
		100*time.Millisecond,
	)
	defer cancel()

	// 数据库更新成功则删除当前缓存，首先要判断是否开启了缓存
	if s.taskCache != nil {
		if err := s.taskCache.DeleteTask(invalidateCtx, id); err != nil {
			s.logger.WarnContext(invalidateCtx, "删除任务缓存失败", "operation", "change_status", "task_id", id, "error", err)
		}
	}
	return nil
}

func (s *TaskService) ChangeStatusOptimistic(ctx context.Context, id int64, newStatus string, expectedVersion int64) (model.Task, error) {
	if newStatus != "pending" && newStatus != "in_progress" && newStatus != "completed" {
		return model.Task{}, ErrInvalidStatus
	}

	task, err := s.taskRepository.ChangeStatusOptimistic(ctx, id, newStatus, expectedVersion)

	if err != nil {
		if errors.Is(err, repository.ErrVersionConflict) {
			s.metrics.RecordOptimisticLockConflict(metrics.OptimisticLockOpChangeStatus)
		}
		return model.Task{}, err
	}

	invalidateCtx, cancel := context.WithTimeout(
		context.WithoutCancel(ctx),
		100*time.Millisecond,
	)
	defer cancel()
	// 数据库更新成功则删除当前缓存，首先要判断是否开启了缓存
	if s.taskCache != nil {
		if err := s.taskCache.DeleteTask(invalidateCtx, id); err != nil {
			s.logger.WarnContext(invalidateCtx, "删除任务缓存失败", "operation", "change_status_optimistic", "task_id", id, "error", err)
		}
	}
	return task, nil
}
