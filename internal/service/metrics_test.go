package service

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/Im-Sage/cloudtask-go/internal/cache"
	"github.com/Im-Sage/cloudtask-go/internal/metrics"
	"github.com/Im-Sage/cloudtask-go/internal/model"
	"github.com/Im-Sage/cloudtask-go/internal/repository"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"golang.org/x/time/rate"
)

type fakeMetricsStore struct {
	taskStore
	getByIDFn    func(ctx context.Context, id int64) (model.Task, error)
	changeOptFn  func(ctx context.Context, id int64, newStatus string, expectedVersion int64) (model.Task, error)
	getByIDCalls atomic.Int32
}

func (s *fakeMetricsStore) GetTaskByID(ctx context.Context, id int64) (model.Task, error) {
	s.getByIDCalls.Add(1)
	if s.getByIDFn != nil {
		return s.getByIDFn(ctx, id)
	}
	return model.Task{ID: id, Title: "task"}, nil
}

func (s *fakeMetricsStore) ChangeStatusOptimistic(ctx context.Context, id int64, newStatus string, expectedVersion int64) (model.Task, error) {
	if s.changeOptFn != nil {
		return s.changeOptFn(ctx, id, newStatus, expectedVersion)
	}
	return model.Task{ID: id, Status: newStatus, Version: expectedVersion + 1}, nil
}

type fakeMetricsCache struct {
	getResultFn  func(ctx context.Context, id int64) (cache.TaskCacheResult, error)
	beginFillFn  func(ctx context.Context, id int64) (string, error)
	finishFillFn func(ctx context.Context, id int64, token string, task *model.Task) (bool, error)
	deleteTaskFn func(ctx context.Context, id int64) error
}

func (c *fakeMetricsCache) GetResult(ctx context.Context, id int64) (cache.TaskCacheResult, error) {
	if c.getResultFn != nil {
		return c.getResultFn(ctx, id)
	}
	return cache.TaskCacheResult{Hit: false}, nil
}

func (c *fakeMetricsCache) BeginFill(ctx context.Context, id int64) (string, error) {
	if c.beginFillFn != nil {
		return c.beginFillFn(ctx, id)
	}
	return "", nil
}

func (c *fakeMetricsCache) FinishFill(ctx context.Context, id int64, token string, task *model.Task) (bool, error) {
	if c.finishFillFn != nil {
		return c.finishFillFn(ctx, id, token, task)
	}
	return true, nil
}

func (c *fakeMetricsCache) DeleteTask(ctx context.Context, id int64) error {
	if c.deleteTaskFn != nil {
		return c.deleteTaskFn(ctx, id)
	}
	return nil
}

func TestServiceMetricsCacheRequests(t *testing.T) {
	reg := metrics.NewRegistry()
	sm := metrics.NewServiceMetrics(reg)
	store := &fakeMetricsStore{}
	tc := &fakeMetricsCache{}
	svc := NewTaskServiceWithMetrics(store, tc, nil, sm)
	ctx := t.Context()

	// hit
	tc.getResultFn = func(context.Context, int64) (cache.TaskCacheResult, error) {
		return cache.TaskCacheResult{Hit: true, Exists: true, Task: model.Task{ID: 1}}, nil
	}
	if _, err := svc.GetTaskByID(ctx, 1); err != nil {
		t.Fatalf("cache hit failed: %v", err)
	}

	// negative_hit
	tc.getResultFn = func(context.Context, int64) (cache.TaskCacheResult, error) {
		return cache.TaskCacheResult{Hit: true, Exists: false}, nil
	}
	if _, err := svc.GetTaskByID(ctx, 2); !errors.Is(err, repository.ErrTaskNotFound) {
		t.Fatalf("negative hit err = %v, want ErrTaskNotFound", err)
	}

	// miss (must NOT be double-counted by the secondary double-check inside DoChan)
	tc.getResultFn = func(context.Context, int64) (cache.TaskCacheResult, error) {
		return cache.TaskCacheResult{Hit: false}, nil
	}
	if _, err := svc.GetTaskByID(ctx, 3); err != nil {
		t.Fatalf("cache miss failed: %v", err)
	}

	// error
	tc.getResultFn = func(context.Context, int64) (cache.TaskCacheResult, error) {
		return cache.TaskCacheResult{}, errors.New("redis unavailable")
	}
	if _, err := svc.GetTaskByID(ctx, 4); err != nil {
		t.Fatalf("cache error fallback failed: %v", err)
	}

	for result, want := range map[string]float64{
		metrics.CacheResultHit:         1,
		metrics.CacheResultNegativeHit: 1,
		metrics.CacheResultMiss:        1,
		metrics.CacheResultError:       1,
	} {
		if got := testutil.ToFloat64(sm.CacheRequestsTotal.WithLabelValues(result)); got != want {
			t.Errorf("cloudtask_cache_requests_total{result=%q} = %v, want %v", result, got, want)
		}
	}
}

func TestServiceMetricsCacheFillOutcomes(t *testing.T) {
	reg := metrics.NewRegistry()
	sm := metrics.NewServiceMetrics(reg)
	store := &fakeMetricsStore{}
	tc := &fakeMetricsCache{}
	svc := NewTaskServiceWithMetrics(store, tc, nil, sm)
	ctx := t.Context()

	// filled
	tc.beginFillFn = func(context.Context, int64) (string, error) { return "loading:1", nil }
	tc.finishFillFn = func(context.Context, int64, string, *model.Task) (bool, error) { return true, nil }
	if _, err := svc.GetTaskByID(ctx, 10); err != nil {
		t.Fatalf("filled case failed: %v", err)
	}

	// aborted
	tc.beginFillFn = func(context.Context, int64) (string, error) { return "loading:2", nil }
	tc.finishFillFn = func(context.Context, int64, string, *model.Task) (bool, error) { return false, nil }
	if _, err := svc.GetTaskByID(ctx, 11); err != nil {
		t.Fatalf("aborted case failed: %v", err)
	}

	// skipped
	tc.beginFillFn = func(context.Context, int64) (string, error) { return "", nil }
	if _, err := svc.GetTaskByID(ctx, 12); err != nil {
		t.Fatalf("skipped case failed: %v", err)
	}

	// error from BeginFill
	tc.beginFillFn = func(context.Context, int64) (string, error) { return "", errors.New("begin fill error") }
	if _, err := svc.GetTaskByID(ctx, 13); err != nil {
		t.Fatalf("begin fill error case failed: %v", err)
	}

	// error from FinishFill
	tc.beginFillFn = func(context.Context, int64) (string, error) { return "loading:3", nil }
	tc.finishFillFn = func(context.Context, int64, string, *model.Task) (bool, error) {
		return false, errors.New("finish fill error")
	}
	if _, err := svc.GetTaskByID(ctx, 14); err != nil {
		t.Fatalf("finish fill error case failed: %v", err)
	}

	for result, want := range map[string]float64{
		metrics.CacheFillFilled:  1,
		metrics.CacheFillAborted: 1,
		metrics.CacheFillSkipped: 1,
		metrics.CacheFillError:   2,
	} {
		if got := testutil.ToFloat64(sm.CacheFillTotal.WithLabelValues(result)); got != want {
			t.Errorf("cloudtask_cache_fill_total{result=%q} = %v, want %v", result, got, want)
		}
	}
}

func TestServiceMetricsSingleflightAndSlots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reg := metrics.NewRegistry()
		sm := metrics.NewServiceMetrics(reg)
		release := make(chan struct{})
		store := &blockingTaskStore{release: release}
		svc := NewTaskServiceWithMetrics(store, (*cache.TaskCache)(nil), nil, sm)

		const concurrency = 20
		var wg sync.WaitGroup
		errCh := make(chan error, concurrency)

		for range concurrency {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := svc.GetTaskByID(t.Context(), 42)
				errCh <- err
			}()
		}

		// Wait until the leader is blocked inside GetTaskByID and the remaining 19 wait in singleflight.
		synctest.Wait()

		if got := store.reads.Load(); got != 1 {
			t.Fatalf("in-flight store reads = %d, want 1", got)
		}
		if got := testutil.ToFloat64(sm.DBLoadSlotsInUse); got != 1 {
			t.Fatalf("cloudtask_db_load_slots_in_use while blocked = %v, want 1", got)
		}

		close(release)
		wg.Wait()
		close(errCh)

		for err := range errCh {
			if err != nil {
				t.Errorf("unexpected GetTaskByID error: %v", err)
			}
		}

		if got := store.reads.Load(); got != 1 {
			t.Errorf("total store reads = %d, want 1", got)
		}
		if got := testutil.ToFloat64(sm.DBLoadSlotsInUse); got != 0 {
			t.Errorf("cloudtask_db_load_slots_in_use after release = %v, want 0", got)
		}
		if got := testutil.ToFloat64(sm.SingleflightCallsTotal.WithLabelValues(metrics.SingleflightResultLeader)); got != 1 {
			t.Errorf("singleflight leader = %v, want 1", got)
		}
		if got := testutil.ToFloat64(sm.SingleflightCallsTotal.WithLabelValues(metrics.SingleflightResultShared)); got != concurrency-1 {
			t.Errorf("singleflight shared = %v, want %d", got, concurrency-1)
		}
	})
}

func TestServiceMetricsRateLimitRejected(t *testing.T) {
	reg := metrics.NewRegistry()
	sm := metrics.NewServiceMetrics(reg)
	store := &fakeMetricsStore{}
	svc := NewTaskServiceWithMetrics(store, nil, nil, sm)
	svc.limiter = rate.NewLimiter(0, 2)

	var okCount, rateLimitedCount int
	for id := int64(1); id <= 5; id++ {
		_, err := svc.GetTaskByID(t.Context(), id)
		switch {
		case err == nil:
			okCount++
		case errors.Is(err, repository.ErrRateLimited):
			rateLimitedCount++
		default:
			t.Fatalf("id=%d unexpected err: %v", id, err)
		}
	}

	if okCount != 2 || rateLimitedCount != 3 {
		t.Fatalf("okCount=%d rateLimitedCount=%d, want 2 and 3", okCount, rateLimitedCount)
	}
	if got := testutil.ToFloat64(sm.RateLimitRejectedTotal.WithLabelValues(metrics.RateLimitResourceTaskReadOrigin)); got != 3 {
		t.Errorf("cloudtask_rate_limit_rejected_total = %v, want 3", got)
	}
}

func TestServiceMetricsOptimisticLockConflict(t *testing.T) {
	reg := metrics.NewRegistry()
	sm := metrics.NewServiceMetrics(reg)
	store := &fakeMetricsStore{}
	svc := NewTaskServiceWithMetrics(store, nil, nil, sm)
	ctx := t.Context()

	// conflict
	store.changeOptFn = func(context.Context, int64, string, int64) (model.Task, error) {
		return model.Task{}, repository.ErrVersionConflict
	}
	if _, err := svc.ChangeStatusOptimistic(ctx, 1, "completed", 1); !errors.Is(err, repository.ErrVersionConflict) {
		t.Fatalf("conflict err = %v, want ErrVersionConflict", err)
	}

	// success (must not increment)
	store.changeOptFn = func(context.Context, int64, string, int64) (model.Task, error) {
		return model.Task{ID: 1, Status: "completed", Version: 2}, nil
	}
	if _, err := svc.ChangeStatusOptimistic(ctx, 1, "completed", 1); err != nil {
		t.Fatalf("success err = %v, want nil", err)
	}

	// not found (must not increment)
	store.changeOptFn = func(context.Context, int64, string, int64) (model.Task, error) {
		return model.Task{}, repository.ErrTaskNotFound
	}
	if _, err := svc.ChangeStatusOptimistic(ctx, 2, "completed", 1); !errors.Is(err, repository.ErrTaskNotFound) {
		t.Fatalf("not found err = %v, want ErrTaskNotFound", err)
	}

	if got := testutil.ToFloat64(sm.OptimisticLockConflictsTotal.WithLabelValues(metrics.OptimisticLockOpChangeStatus)); got != 1 {
		t.Errorf("cloudtask_optimistic_lock_conflicts_total = %v, want 1", got)
	}
}
