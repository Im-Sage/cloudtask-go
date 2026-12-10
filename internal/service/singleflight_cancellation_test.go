package service

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/Im-Sage/cloudtask-go/internal/model"
)

// 让查询停在仓储层，直到测试放行或查询自己的 context 被取消。
type blockingTaskStore struct {
	taskStore
	release chan struct{}
	reads   atomic.Int32
}

func (s *blockingTaskStore) GetTaskByID(ctx context.Context, id int64) (model.Task, error) {
	s.reads.Add(1)
	select {
	case <-ctx.Done():
		return model.Task{}, ctx.Err()
	case <-s.release:
		return model.Task{ID: id, Title: "共享查询结果"}, nil
	}
}

func TestSingleflightCancellationIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &blockingTaskStore{release: make(chan struct{})}
		svc := NewTaskService(store, nil, nil)
		want := model.Task{ID: 12, Title: "共享查询结果"}
		type result struct {
			task model.Task
			err  error
		}
		request := func(ctx context.Context) <-chan result {
			done := make(chan result, 1)
			go func() {
				task, err := svc.GetTaskByID(ctx, want.ID)
				done <- result{task, err}
			}()
			return done
		}

		ctxA, cancelA := context.WithCancel(t.Context())
		defer cancelA()
		a := request(ctxA)
		synctest.Wait() // A 已开始查库，查询停在 release。
		if got := store.reads.Load(); got != 1 {
			t.Fatalf("A 发起的回源次数 = %d，期望 1", got)
		}

		b := request(t.Context())
		c := request(t.Context())
		synctest.Wait() // B、C 都已加入等待，再取消 A。
		cancelA()
		synctest.Wait()
		select {
		case got := <-a:
			if !errors.Is(got.err, context.Canceled) {
				t.Fatalf("A 返回错误 %v，期望 context.Canceled", got.err)
			}
		default:
			t.Fatal("A 取消后仍在等待回源")
		}

		close(store.release)
		for name, done := range map[string]<-chan result{"B": b, "C": c} {
			got := <-done
			if got.err != nil || got.task != want {
				t.Errorf("%s 返回 (%+v, %v)，期望 (%+v, nil)", name, got.task, got.err, want)
			}
		}
		if got := store.reads.Load(); got != 1 {
			t.Errorf("同一 ID 的回源次数 = %d，期望 1", got)
		}
	})
}
