package cache

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/Im-Sage/cloudtask-go/internal/model"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

var ErrCacheMiss = redis.Nil

type TaskCache struct {
	client *redis.Client
}

func NewTaskCache(client *redis.Client) *TaskCache {
	return &TaskCache{
		client: client,
	}
}

// Redis 中保存的JSON格式
type taskCacheEntry struct {
	Exists bool        `json:"exists"`
	Task   *model.Task `json:"task,omitempty"`
}

// 返回给Service的缓存查询结果
type TaskCacheResult struct {
	Hit    bool
	Exists bool
	Task   model.Task
}

func taskKey2(id int64) string {
	return fmt.Sprintf("cloudtask:task:%d:v2", id)
}

// randomTTL 返回 [base, base+maxJitter) 范围内的随机 TTL。
// base 必须大于 0，maxJitter 必须非负。
func randomTTL(base, maxJitter time.Duration) time.Duration {
	if maxJitter == 0 {
		return base
	}
	return base + time.Duration(rand.Int64N(int64(maxJitter)))
}

// BeginFill 在查数据库前尝试领取回填令牌。返回空串表示本次只查库。
func (c *TaskCache) BeginFill(ctx context.Context, id int64) (string, error) {
	redisCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()

	token := "loading:" + uuid.NewString()
	key := taskKey2(id)
	ok, err := c.client.SetNX(redisCtx, key, token, 3*time.Second).Result()
	if err != nil || !ok {
		return "", err // 该请求没有回填缓存的资格
	}
	return token, nil // 有回填缓存的资格
}

// ~= 是不等于的意思

var fillIfOwner = redis.NewScript(`
    if redis.call("GET", KEYS[1]) ~= ARGV[1] then
        return 0
    end
    redis.call("SET", KEYS[1], ARGV[2], "PX", ARGV[3])
    return 1
`)

// FinishFill 仅在令牌仍有效时回填。task 为 nil 表示数据库确认任务不存在。
func (c *TaskCache) FinishFill(
	ctx context.Context, id int64, token string, task *model.Task,
) (bool, error) {
	if token == "" {
		return false, nil
	}

	data, err := json.Marshal(taskCacheEntry{Exists: task != nil, Task: task})
	if err != nil {
		return false, err
	}

	redisCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()

	ttl := randomTTL(10*time.Second, 60*time.Second)
	key := taskKey2(id)
	n, err := fillIfOwner.Run(
		redisCtx, c.client, []string{key}, token, data, ttl.Milliseconds(),
	).Int64()
	return n == 1, err
}

// 从cache中读取task
func (c *TaskCache) GetResult(ctx context.Context, id int64) (TaskCacheResult, error) {
	key := taskKey2(id)
	data, err := c.client.Get(ctx, key).Bytes()
	if errors.Is(err, ErrCacheMiss) {
		// 没有这个key
		return TaskCacheResult{
			Hit:    false,
			Exists: false,
			Task:   model.Task{},
		}, nil
	}
	if err != nil {
		return TaskCacheResult{
			Hit:    false,
			Exists: false,
			Task:   model.Task{},
		}, err
	}
	// loading 表示当前有人正在查库，其他请求读到它时按缓存未命中处理
	if bytes.HasPrefix(data, []byte("loading:")) {
		return TaskCacheResult{Hit: false}, nil
	}
	var entry taskCacheEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		return TaskCacheResult{
			Hit:    false,
			Exists: false,
			Task:   model.Task{},
		}, err
	}
	if !entry.Exists { // 有key但存入的是用SetNotFound，空值标记
		return TaskCacheResult{
			Hit:    true,
			Exists: false,
		}, nil
	}
	if entry.Task == nil || entry.Task.ID != id {
		return TaskCacheResult{}, fmt.Errorf("任务缓存内容无效：id=%d", id)
	}
	// key存在且data不是空值
	return TaskCacheResult{
		Hit:    true,
		Exists: true,
		Task:   *entry.Task,
	}, err
}

// 向cache中写入task
func (c *TaskCache) SetEntry(ctx context.Context, id int64, task model.Task) error {
	writeCtx, writeCancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer writeCancel()
	// 装填Entry
	var taskEntry taskCacheEntry
	taskEntry.Exists = true
	taskEntry.Task = &task
	// 序列化为json
	data, err := json.Marshal(taskEntry)
	if err != nil {
		return err
	}
	key := taskKey2(id)

	ttl := randomTTL(10*time.Second, 60*time.Second)
	err = c.client.Set(writeCtx, key, data, ttl).Err()
	if err != nil {
		return err
	}
	return nil
}

// 从cache中删除数据
func (c *TaskCache) DeleteTask(ctx context.Context, id int64) error {
	// 先判断目标记录是否在cache中
	key := taskKey2(id)
	// 删除cache中数据
	if err := c.client.Del(ctx, key).Err(); err != nil {
		return err
	}
	return nil
}

func (c *TaskCache) SetNotFound(ctx context.Context, id int64) error {
	writeNotCtx, writeNotCancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer writeNotCancel()
	var entry taskCacheEntry
	entry.Exists = false
	entry.Task = nil
	// 将entry转化为json
	data, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	ttl := randomTTL(10*time.Second, 60*time.Second)
	if err := c.client.Set(writeNotCtx, taskKey2(id), data, ttl).Err(); err != nil {
		return err
	}
	return nil
}
