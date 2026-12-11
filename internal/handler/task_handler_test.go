package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Im-Sage/cloudtask-go/internal/model"
	"github.com/Im-Sage/cloudtask-go/internal/repository"
	"github.com/Im-Sage/cloudtask-go/internal/service"
)

func sampleTask(id int64, status string, version int64) model.Task {
	now := time.Date(2026, 12, 11, 9, 30, 0, 0, time.UTC)
	return model.Task{
		ID:          id,
		Title:       "Deploy CloudTask",
		Description: "Verify handler HTTP contract",
		Status:      status,
		Version:     version,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
}

func TestGetTaskByID(t *testing.T) {
	t.Run("合法ID返回任务", func(t *testing.T) {
		fake := newFakeTaskService(t)
		want := sampleTask(42, "pending", 1)
		fake.getTaskByIDFn = func(ctx context.Context, id int64) (model.Task, error) {
			return want, nil
		}

		router := NewRouter(fake, newFakeDatabasePinger(t), discardLogger())
		rec := performRequest(router, http.MethodGet, "/tasks/42", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
		}
		assertJSONContentType(t, rec)

		var got model.Task
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("unmarshal response failed: %v", err)
		}
		assertTaskEqual(t, got, want)

		if len(fake.getByIDCalls) != 1 || fake.getByIDCalls[0] != 42 {
			t.Errorf("GetTaskByID calls = %v, want [42]", fake.getByIDCalls)
		}
	})

	invalidIDTests := []struct {
		name string
		id   string
	}{
		{name: "非数字ID", id: "abc"},
		{name: "零值ID", id: "0"},
		{name: "负数ID", id: "-5"},
		{name: "超出int64范围ID", id: "9223372036854775808"},
	}

	for _, tt := range invalidIDTests {
		t.Run("非法ID_"+tt.name, func(t *testing.T) {
			fake := newFakeTaskService(t)
			router := NewRouter(fake, newFakeDatabasePinger(t), discardLogger())

			rec := performRequest(router, http.MethodGet, "/tasks/"+tt.id, "")
			assertErrorResponse(t, rec, http.StatusBadRequest, "INVALID_ID")
			if fake.totalCalls() != 0 {
				t.Errorf("expected 0 service calls, got %d", fake.totalCalls())
			}
		})
	}

	errorTests := []struct {
		name       string
		svcErr     error
		wantStatus int
		wantCode   string
	}{
		{
			name:       "任务不存在",
			svcErr:     repository.ErrTaskNotFound,
			wantStatus: http.StatusNotFound,
			wantCode:   "TASK_NOT_FOUND",
		},
		{
			name:       "限流直接错误映射429",
			svcErr:     repository.ErrRateLimited,
			wantStatus: http.StatusTooManyRequests,
			wantCode:   "RATE_LIMITED",
		},
		{
			name:       "包装后的限流错误映射429",
			svcErr:     fmt.Errorf("query failed: %w", repository.ErrRateLimited),
			wantStatus: http.StatusTooManyRequests,
			wantCode:   "RATE_LIMITED",
		},
		{
			name:       "未知内部错误映射500",
			svcErr:     errors.New("unexpected db error"),
			wantStatus: http.StatusInternalServerError,
			wantCode:   "INTERNAL_ERROR",
		},
	}

	for _, tt := range errorTests {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFakeTaskService(t)
			fake.getTaskByIDFn = func(ctx context.Context, id int64) (model.Task, error) {
				return model.Task{}, tt.svcErr
			}

			router := NewRouter(fake, newFakeDatabasePinger(t), discardLogger())
			rec := performRequest(router, http.MethodGet, "/tasks/7", "")
			assertErrorResponse(t, rec, tt.wantStatus, tt.wantCode)

			if len(fake.getByIDCalls) != 1 || fake.getByIDCalls[0] != 7 {
				t.Errorf("GetTaskByID calls = %v, want [7]", fake.getByIDCalls)
			}
		})
	}
}

func TestCreateTask(t *testing.T) {
	t.Run("正常创建返回201和任务详情", func(t *testing.T) {
		fake := newFakeTaskService(t)
		want := sampleTask(101, "pending", 1)
		want.Title = "Build CI"
		want.Description = "Add handler tests"
		fake.createTaskFn = func(ctx context.Context, title, description string) (model.Task, error) {
			return want, nil
		}

		router := NewRouter(fake, newFakeDatabasePinger(t), discardLogger())
		rec := performRequest(router, http.MethodPost, "/tasks", `{"title":"Build CI","description":"Add handler tests"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201; body = %s", rec.Code, rec.Body.String())
		}
		assertJSONContentType(t, rec)

		var got model.Task
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("unmarshal response failed: %v", err)
		}
		assertTaskEqual(t, got, want)

		if len(fake.createCalls) != 1 {
			t.Fatalf("CreateTask calls = %d, want 1", len(fake.createCalls))
		}
		if fake.createCalls[0].title != "Build CI" || fake.createCalls[0].description != "Add handler tests" {
			t.Errorf("CreateTask args = %+v, want title=%q description=%q", fake.createCalls[0], "Build CI", "Add handler tests")
		}
	})

	dtoErrorTests := []struct {
		name string
		body string
	}{
		{
			name: "非法JSON",
			body: `{invalid`,
		},
		{
			name: "缺少title",
			body: `{"description":"only desc"}`,
		},
		{
			name: "缺少description",
			body: `{"title":"only title"}`,
		},
		{
			name: "title超过200字符",
			body: fmt.Sprintf(`{"title":%q,"description":"valid desc"}`, strings.Repeat("a", 201)),
		},
	}

	for _, tt := range dtoErrorTests {
		t.Run("DTO校验失败_"+tt.name, func(t *testing.T) {
			fake := newFakeTaskService(t)
			router := NewRouter(fake, newFakeDatabasePinger(t), discardLogger())

			rec := performRequest(router, http.MethodPost, "/tasks", tt.body)
			assertErrorResponse(t, rec, http.StatusBadRequest, "INVALID_REQUEST")
			if fake.totalCalls() != 0 {
				t.Errorf("expected 0 service calls, got %d", fake.totalCalls())
			}
		})
	}

	serviceErrorTests := []struct {
		name       string
		svcErr     error
		wantStatus int
		wantCode   string
	}{
		{
			name:       "Service返回ErrInvalidTitle",
			svcErr:     service.ErrInvalidTitle,
			wantStatus: http.StatusBadRequest,
			wantCode:   "INVALID_TITLE",
		},
		{
			name:       "Service返回ErrInvalidDescription",
			svcErr:     service.ErrInvalidDescription,
			wantStatus: http.StatusBadRequest,
			wantCode:   "INVALID_DESCRIPTION",
		},
		{
			name:       "Service内部错误",
			svcErr:     errors.New("insert failed"),
			wantStatus: http.StatusInternalServerError,
			wantCode:   "INTERNAL_ERROR",
		},
	}

	for _, tt := range serviceErrorTests {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFakeTaskService(t)
			fake.createTaskFn = func(ctx context.Context, title, description string) (model.Task, error) {
				return model.Task{}, tt.svcErr
			}

			router := NewRouter(fake, newFakeDatabasePinger(t), discardLogger())
			rec := performRequest(router, http.MethodPost, "/tasks", `{"title":"Valid","description":"Valid"}`)
			assertErrorResponse(t, rec, tt.wantStatus, tt.wantCode)

			if len(fake.createCalls) != 1 {
				t.Errorf("CreateTask calls = %d, want 1", len(fake.createCalls))
			}
		})
	}
}

func TestGetAllTasks(t *testing.T) {
	successTests := []struct {
		name       string
		target     string
		wantLimit  int
		wantOffset int
		wantStatus string
		tasks      []model.Task
	}{
		{
			name:       "无查询参数使用默认值",
			target:     "/tasks",
			wantLimit:  10,
			wantOffset: 0,
			wantStatus: "pending",
			tasks:      []model.Task{sampleTask(1, "pending", 1)},
		},
		{
			name:       "合法分页与in_progress状态",
			target:     "/tasks?limit=25&offset=50&status=in_progress",
			wantLimit:  25,
			wantOffset: 50,
			wantStatus: "in_progress",
			tasks:      []model.Task{sampleTask(2, "in_progress", 2)},
		},
		{
			name:       "limit最小边界值1与offset为0",
			target:     "/tasks?limit=1&offset=0&status=pending",
			wantLimit:  1,
			wantOffset: 0,
			wantStatus: "pending",
			tasks:      []model.Task{sampleTask(3, "pending", 1)},
		},
		{
			name:       "limit最大边界值100与completed合法状态回归",
			target:     "/tasks?limit=100&offset=0&status=completed",
			wantLimit:  100,
			wantOffset: 0,
			wantStatus: "completed",
			tasks:      []model.Task{sampleTask(4, "completed", 3)},
		},
	}

	for _, tt := range successTests {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFakeTaskService(t)
			fake.getAllTasksFn = func(ctx context.Context, limit, offset int, status string) ([]model.Task, error) {
				return tt.tasks, nil
			}

			router := NewRouter(fake, newFakeDatabasePinger(t), discardLogger())
			rec := performRequest(router, http.MethodGet, tt.target, "")
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
			}
			assertJSONContentType(t, rec)

			var got []model.Task
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("unmarshal task list failed: %v", err)
			}
			if len(got) != len(tt.tasks) {
				t.Fatalf("len(tasks) = %d, want %d", len(got), len(tt.tasks))
			}
			for i := range tt.tasks {
				assertTaskEqual(t, got[i], tt.tasks[i])
			}

			if len(fake.getAllCalls) != 1 {
				t.Fatalf("GetAllTasks calls = %d, want 1", len(fake.getAllCalls))
			}
			call := fake.getAllCalls[0]
			if call.limit != tt.wantLimit || call.offset != tt.wantOffset || call.status != tt.wantStatus {
				t.Errorf("GetAllTasks args = %+v, want limit=%d offset=%d status=%q", call, tt.wantLimit, tt.wantOffset, tt.wantStatus)
			}
		})
	}

	invalidQueryTests := []struct {
		name     string
		target   string
		wantCode string
	}{
		{name: "limit为0", target: "/tasks?limit=0", wantCode: "INVALID_LIMIT"},
		{name: "limit为负数", target: "/tasks?limit=-1", wantCode: "INVALID_LIMIT"},
		{name: "limit超过100", target: "/tasks?limit=101", wantCode: "INVALID_LIMIT"},
		{name: "limit非数字", target: "/tasks?limit=abc", wantCode: "INVALID_LIMIT"},
		{name: "offset为负数", target: "/tasks?offset=-1", wantCode: "INVALID_OFFSET"},
		{name: "offset非数字", target: "/tasks?offset=abc", wantCode: "INVALID_OFFSET"},
		{name: "非法status", target: "/tasks?status=done", wantCode: "INVALID_STATUS"},
	}

	for _, tt := range invalidQueryTests {
		t.Run("非法查询参数_"+tt.name, func(t *testing.T) {
			fake := newFakeTaskService(t)
			router := NewRouter(fake, newFakeDatabasePinger(t), discardLogger())

			rec := performRequest(router, http.MethodGet, tt.target, "")
			assertErrorResponse(t, rec, http.StatusBadRequest, tt.wantCode)
			if fake.totalCalls() != 0 {
				t.Errorf("expected 0 service calls, got %d", fake.totalCalls())
			}
		})
	}

	t.Run("Service内部错误返回500", func(t *testing.T) {
		fake := newFakeTaskService(t)
		fake.getAllTasksFn = func(ctx context.Context, limit, offset int, status string) ([]model.Task, error) {
			return nil, errors.New("query list failed")
		}

		router := NewRouter(fake, newFakeDatabasePinger(t), discardLogger())
		rec := performRequest(router, http.MethodGet, "/tasks", "")
		assertErrorResponse(t, rec, http.StatusInternalServerError, "INTERNAL_ERROR")
		if len(fake.getAllCalls) != 1 {
			t.Errorf("GetAllTasks calls = %d, want 1", len(fake.getAllCalls))
		}
	})
}

func TestUpdateTask(t *testing.T) {
	t.Run("正常更新返回200和更新后任务", func(t *testing.T) {
		fake := newFakeTaskService(t)
		want := sampleTask(8, "in_progress", 2)
		want.Title = "Updated Title"
		fake.updateTaskFn = func(ctx context.Context, id int64, title, status string) (model.Task, error) {
			return want, nil
		}

		router := NewRouter(fake, newFakeDatabasePinger(t), discardLogger())
		rec := performRequest(router, http.MethodPut, "/tasks/8", `{"title":"Updated Title","status":"in_progress"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
		}
		assertJSONContentType(t, rec)

		var got model.Task
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("unmarshal response failed: %v", err)
		}
		assertTaskEqual(t, got, want)

		if len(fake.updateCalls) != 1 {
			t.Fatalf("UpdateTask calls = %d, want 1", len(fake.updateCalls))
		}
		call := fake.updateCalls[0]
		if call.id != 8 || call.title != "Updated Title" || call.status != "in_progress" {
			t.Errorf("UpdateTask args = %+v, want id=8 title=%q status=%q", call, "Updated Title", "in_progress")
		}
	})

	preCheckTests := []struct {
		name     string
		target   string
		body     string
		wantCode string
	}{
		{
			name:     "非法JSON",
			target:   "/tasks/8",
			body:     `{bad`,
			wantCode: "INVALID_REQUEST",
		},
		{
			name:     "缺少title",
			target:   "/tasks/8",
			body:     `{"status":"pending"}`,
			wantCode: "INVALID_REQUEST",
		},
		{
			name:     "DTO校验非法status",
			target:   "/tasks/8",
			body:     `{"title":"Valid","status":"archived"}`,
			wantCode: "INVALID_REQUEST",
		},
		{
			name:     "非法ID_非数字",
			target:   "/tasks/abc",
			body:     `{"title":"Valid","status":"pending"}`,
			wantCode: "INVALID_ID",
		},
		{
			name:     "非法ID_0",
			target:   "/tasks/0",
			body:     `{"title":"Valid","status":"pending"}`,
			wantCode: "INVALID_ID",
		},
		{
			name:     "非法ID_负数",
			target:   "/tasks/-1",
			body:     `{"title":"Valid","status":"pending"}`,
			wantCode: "INVALID_ID",
		},
	}

	for _, tt := range preCheckTests {
		t.Run("前置校验失败_"+tt.name, func(t *testing.T) {
			fake := newFakeTaskService(t)
			router := NewRouter(fake, newFakeDatabasePinger(t), discardLogger())

			rec := performRequest(router, http.MethodPut, tt.target, tt.body)
			assertErrorResponse(t, rec, http.StatusBadRequest, tt.wantCode)
			if fake.totalCalls() != 0 {
				t.Errorf("expected 0 service calls, got %d", fake.totalCalls())
			}
		})
	}

	serviceErrorTests := []struct {
		name       string
		body       string
		svcErr     error
		wantStatus int
		wantCode   string
	}{
		{
			name:       "任务不存在",
			body:       `{"title":"Valid","status":"completed"}`,
			svcErr:     repository.ErrTaskNotFound,
			wantStatus: http.StatusNotFound,
			wantCode:   "TASK_NOT_FOUND",
		},
		{
			name:       "Service返回ErrInvalidStatus",
			body:       `{"title":"Valid","status":"completed"}`,
			svcErr:     service.ErrInvalidStatus,
			wantStatus: http.StatusBadRequest,
			wantCode:   "INVALID_STATUS",
		},
		{
			name:       "Service返回ErrInvalidTitle",
			body:       `{"title":"   ","status":"completed"}`,
			svcErr:     service.ErrInvalidTitle,
			wantStatus: http.StatusBadRequest,
			wantCode:   "INVALID_TITLE",
		},
		{
			name:       "内部错误",
			body:       `{"title":"Valid","status":"completed"}`,
			svcErr:     errors.New("update failed"),
			wantStatus: http.StatusInternalServerError,
			wantCode:   "INTERNAL_ERROR",
		},
	}

	for _, tt := range serviceErrorTests {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFakeTaskService(t)
			fake.updateTaskFn = func(ctx context.Context, id int64, title, status string) (model.Task, error) {
				return model.Task{}, tt.svcErr
			}

			router := NewRouter(fake, newFakeDatabasePinger(t), discardLogger())
			rec := performRequest(router, http.MethodPut, "/tasks/8", tt.body)
			assertErrorResponse(t, rec, tt.wantStatus, tt.wantCode)

			if len(fake.updateCalls) != 1 {
				t.Errorf("UpdateTask calls = %d, want 1", len(fake.updateCalls))
			}
		})
	}
}

func TestDeleteTask(t *testing.T) {
	t.Run("正常删除返回200和成功消息", func(t *testing.T) {
		fake := newFakeTaskService(t)
		fake.deleteTaskFn = func(ctx context.Context, id int64) error {
			return nil
		}

		router := NewRouter(fake, newFakeDatabasePinger(t), discardLogger())
		rec := performRequest(router, http.MethodDelete, "/tasks/9", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
		}
		assertJSONContentType(t, rec)

		var resp map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal response failed: %v", err)
		}
		if resp["message"] != "删除成功" {
			t.Errorf("message = %q, want %q", resp["message"], "删除成功")
		}
		if len(fake.deleteCalls) != 1 || fake.deleteCalls[0] != 9 {
			t.Errorf("DeleteTask calls = %v, want [9]", fake.deleteCalls)
		}
	})

	for _, id := range []string{"abc", "0", "-3", "9223372036854775808"} {
		t.Run("非法ID_"+id, func(t *testing.T) {
			fake := newFakeTaskService(t)
			router := NewRouter(fake, newFakeDatabasePinger(t), discardLogger())

			rec := performRequest(router, http.MethodDelete, "/tasks/"+id, "")
			assertErrorResponse(t, rec, http.StatusBadRequest, "INVALID_ID")
			if fake.totalCalls() != 0 {
				t.Errorf("expected 0 service calls, got %d", fake.totalCalls())
			}
		})
	}

	errorTests := []struct {
		name       string
		svcErr     error
		wantStatus int
		wantCode   string
	}{
		{
			name:       "任务不存在",
			svcErr:     repository.ErrTaskNotFound,
			wantStatus: http.StatusNotFound,
			wantCode:   "TASK_NOT_FOUND",
		},
		{
			name:       "内部错误",
			svcErr:     errors.New("delete failed"),
			wantStatus: http.StatusInternalServerError,
			wantCode:   "INTERNAL_ERROR",
		},
	}

	for _, tt := range errorTests {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFakeTaskService(t)
			fake.deleteTaskFn = func(ctx context.Context, id int64) error {
				return tt.svcErr
			}

			router := NewRouter(fake, newFakeDatabasePinger(t), discardLogger())
			rec := performRequest(router, http.MethodDelete, "/tasks/9", "")
			assertErrorResponse(t, rec, tt.wantStatus, tt.wantCode)

			if len(fake.deleteCalls) != 1 || fake.deleteCalls[0] != 9 {
				t.Errorf("DeleteTask calls = %v, want [9]", fake.deleteCalls)
			}
		})
	}
}

func TestChangeStatusPessimistic(t *testing.T) {
	t.Run("仅传status不传expected_version成功返回200", func(t *testing.T) {
		fake := newFakeTaskService(t)
		fake.changeStatusFn = func(ctx context.Context, id int64, newStatus string) error {
			return nil
		}

		router := NewRouter(fake, newFakeDatabasePinger(t), discardLogger())
		rec := performRequest(router, http.MethodPatch, "/tasks/15", `{"status":"completed"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
		}
		assertJSONContentType(t, rec)

		var resp map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal response failed: %v", err)
		}
		if resp["message"] != "更新成功" {
			t.Errorf("message = %q, want %q", resp["message"], "更新成功")
		}
		if len(fake.changeStatusCalls) != 1 {
			t.Fatalf("ChangeStatus calls = %d, want 1", len(fake.changeStatusCalls))
		}
		if fake.changeStatusCalls[0].id != 15 || fake.changeStatusCalls[0].newStatus != "completed" {
			t.Errorf("ChangeStatus args = %+v, want id=15 newStatus=%q", fake.changeStatusCalls[0], "completed")
		}
	})

	preCheckTests := []struct {
		name     string
		target   string
		body     string
		wantCode string
	}{
		{name: "非法ID_非数字", target: "/tasks/abc", body: `{"status":"completed"}`, wantCode: "INVALID_ID"},
		{name: "非法ID_0", target: "/tasks/0", body: `{"status":"completed"}`, wantCode: "INVALID_ID"},
		{name: "非法ID_负数", target: "/tasks/-1", body: `{"status":"completed"}`, wantCode: "INVALID_ID"},
		{name: "非法JSON", target: "/tasks/15", body: `{bad`, wantCode: "INVALID_REQUEST"},
	}

	for _, tt := range preCheckTests {
		t.Run("前置校验失败_"+tt.name, func(t *testing.T) {
			fake := newFakeTaskService(t)
			router := NewRouter(fake, newFakeDatabasePinger(t), discardLogger())

			rec := performRequest(router, http.MethodPatch, tt.target, tt.body)
			assertErrorResponse(t, rec, http.StatusBadRequest, tt.wantCode)
			if fake.totalCalls() != 0 {
				t.Errorf("expected 0 service calls, got %d", fake.totalCalls())
			}
		})
	}

	serviceErrorTests := []struct {
		name       string
		body       string
		svcErr     error
		wantStatus int
		wantCode   string
	}{
		{
			name:       "Service返回ErrInvalidStatus",
			body:       `{"status":"bad_status"}`,
			svcErr:     service.ErrInvalidStatus,
			wantStatus: http.StatusBadRequest,
			wantCode:   "INVALID_STATUS",
		},
		{
			name:       "任务不存在",
			body:       `{"status":"completed"}`,
			svcErr:     repository.ErrTaskNotFound,
			wantStatus: http.StatusNotFound,
			wantCode:   "TASK_NOT_FOUND",
		},
		{
			name:       "内部错误",
			body:       `{"status":"completed"}`,
			svcErr:     errors.New("change status failed"),
			wantStatus: http.StatusInternalServerError,
			wantCode:   "INTERNAL_ERROR",
		},
	}

	for _, tt := range serviceErrorTests {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFakeTaskService(t)
			fake.changeStatusFn = func(ctx context.Context, id int64, newStatus string) error {
				return tt.svcErr
			}

			router := NewRouter(fake, newFakeDatabasePinger(t), discardLogger())
			rec := performRequest(router, http.MethodPatch, "/tasks/15", tt.body)
			assertErrorResponse(t, rec, tt.wantStatus, tt.wantCode)

			if len(fake.changeStatusCalls) != 1 {
				t.Errorf("ChangeStatus calls = %d, want 1", len(fake.changeStatusCalls))
			}
		})
	}
}

func TestChangeStatusOptimistic(t *testing.T) {
	t.Run("合法status和expected_version返回200与data", func(t *testing.T) {
		fake := newFakeTaskService(t)
		want := sampleTask(21, "completed", 2)
		fake.changeStatusOptimisticFn = func(ctx context.Context, id int64, newStatus string, expectedVersion int64) (model.Task, error) {
			return want, nil
		}

		router := NewRouter(fake, newFakeDatabasePinger(t), discardLogger())
		rec := performRequest(router, http.MethodPatch, "/tasks/opm/21", `{"status":"completed","expected_version":1}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
		}
		assertJSONContentType(t, rec)

		var resp struct {
			Message string     `json:"message"`
			Data    model.Task `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal response failed: %v", err)
		}
		if resp.Message != "更新成功" {
			t.Errorf("message = %q, want %q", resp.Message, "更新成功")
		}
		assertTaskEqual(t, resp.Data, want)

		if len(fake.changeStatusOptimisticCalls) != 1 {
			t.Fatalf("ChangeStatusOptimistic calls = %d, want 1", len(fake.changeStatusOptimisticCalls))
		}
		call := fake.changeStatusOptimisticCalls[0]
		if call.id != 21 || call.newStatus != "completed" || call.expectedVersion != 1 {
			t.Errorf("ChangeStatusOptimistic args = %+v, want id=21 status=%q expectedVersion=1", call, "completed")
		}
	})

	preCheckTests := []struct {
		name     string
		target   string
		body     string
		wantCode string
	}{
		{name: "非法ID_非数字", target: "/tasks/opm/abc", body: `{"status":"completed","expected_version":1}`, wantCode: "INVALID_ID"},
		{name: "非法ID_0", target: "/tasks/opm/0", body: `{"status":"completed","expected_version":1}`, wantCode: "INVALID_ID"},
		{name: "非法ID_负数", target: "/tasks/opm/-1", body: `{"status":"completed","expected_version":1}`, wantCode: "INVALID_ID"},
		{name: "非法JSON", target: "/tasks/opm/21", body: `{bad`, wantCode: "INVALID_REQUEST"},
		{name: "缺少expected_version", target: "/tasks/opm/21", body: `{"status":"completed"}`, wantCode: "INVALID_REQUEST"},
		{name: "expected_version为0", target: "/tasks/opm/21", body: `{"status":"completed","expected_version":0}`, wantCode: "INVALID_REQUEST"},
		{name: "expected_version为负数", target: "/tasks/opm/21", body: `{"status":"completed","expected_version":-1}`, wantCode: "INVALID_REQUEST"},
		{name: "expected_version类型错误", target: "/tasks/opm/21", body: `{"status":"completed","expected_version":"abc"}`, wantCode: "INVALID_REQUEST"},
	}

	for _, tt := range preCheckTests {
		t.Run("前置校验失败_"+tt.name, func(t *testing.T) {
			fake := newFakeTaskService(t)
			router := NewRouter(fake, newFakeDatabasePinger(t), discardLogger())

			rec := performRequest(router, http.MethodPatch, tt.target, tt.body)
			assertErrorResponse(t, rec, http.StatusBadRequest, tt.wantCode)
			if fake.totalCalls() != 0 {
				t.Errorf("expected 0 service calls, got %d", fake.totalCalls())
			}
		})
	}

	serviceErrorTests := []struct {
		name       string
		body       string
		svcErr     error
		wantStatus int
		wantCode   string
	}{
		{
			name:       "版本冲突映射409",
			body:       `{"status":"completed","expected_version":1}`,
			svcErr:     repository.ErrVersionConflict,
			wantStatus: http.StatusConflict,
			wantCode:   "TASK_VERSION_CONFLICT",
		},
		{
			name:       "包装后的版本冲突映射409",
			body:       `{"status":"completed","expected_version":1}`,
			svcErr:     fmt.Errorf("optimistic update: %w", repository.ErrVersionConflict),
			wantStatus: http.StatusConflict,
			wantCode:   "TASK_VERSION_CONFLICT",
		},
		{
			name:       "Service返回ErrInvalidStatus",
			body:       `{"status":"bad_status","expected_version":1}`,
			svcErr:     service.ErrInvalidStatus,
			wantStatus: http.StatusBadRequest,
			wantCode:   "INVALID_STATUS",
		},
		{
			name:       "任务不存在",
			body:       `{"status":"completed","expected_version":1}`,
			svcErr:     repository.ErrTaskNotFound,
			wantStatus: http.StatusNotFound,
			wantCode:   "TASK_NOT_FOUND",
		},
		{
			name:       "内部错误",
			body:       `{"status":"completed","expected_version":1}`,
			svcErr:     errors.New("optimistic update failed"),
			wantStatus: http.StatusInternalServerError,
			wantCode:   "INTERNAL_ERROR",
		},
	}

	for _, tt := range serviceErrorTests {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFakeTaskService(t)
			fake.changeStatusOptimisticFn = func(ctx context.Context, id int64, newStatus string, expectedVersion int64) (model.Task, error) {
				return model.Task{}, tt.svcErr
			}

			router := NewRouter(fake, newFakeDatabasePinger(t), discardLogger())
			rec := performRequest(router, http.MethodPatch, "/tasks/opm/21", tt.body)
			assertErrorResponse(t, rec, tt.wantStatus, tt.wantCode)

			if len(fake.changeStatusOptimisticCalls) != 1 {
				t.Errorf("ChangeStatusOptimistic calls = %d, want 1", len(fake.changeStatusOptimisticCalls))
			}
		})
	}
}

func TestPatchLockingDTODifference(t *testing.T) {
	const samePayload = `{"status":"completed"}`

	t.Run("悲观锁允许仅传status进入业务", func(t *testing.T) {
		fake := newFakeTaskService(t)
		fake.changeStatusFn = func(ctx context.Context, id int64, newStatus string) error {
			return nil
		}

		router := NewRouter(fake, newFakeDatabasePinger(t), discardLogger())
		rec := performRequest(router, http.MethodPatch, "/tasks/10", samePayload)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
		}
		if len(fake.changeStatusCalls) != 1 || len(fake.changeStatusOptimisticCalls) != 0 {
			t.Errorf("unexpected calls: changeStatus=%d optimistic=%d", len(fake.changeStatusCalls), len(fake.changeStatusOptimisticCalls))
		}
	})

	t.Run("乐观锁在仅传status时因缺少expected_version返回400", func(t *testing.T) {
		fake := newFakeTaskService(t)
		router := NewRouter(fake, newFakeDatabasePinger(t), discardLogger())

		rec := performRequest(router, http.MethodPatch, "/tasks/opm/10", samePayload)
		assertErrorResponse(t, rec, http.StatusBadRequest, "INVALID_REQUEST")
		if fake.totalCalls() != 0 {
			t.Errorf("expected 0 service calls, got %d", fake.totalCalls())
		}
	})
}

func TestLogInternalError(t *testing.T) {
	t.Run("普通内部错误输出结构化ERROR日志", func(t *testing.T) {
		var logBuf bytes.Buffer
		logger := slog.New(slog.NewJSONHandler(&logBuf, nil))

		fake := newFakeTaskService(t)
		fake.getTaskByIDFn = func(ctx context.Context, id int64) (model.Task, error) {
			return model.Task{}, errors.New("connection reset")
		}

		router := NewRouter(fake, newFakeDatabasePinger(t), logger)
		rec := performRequest(router, http.MethodGet, "/tasks/12", "")
		assertErrorResponse(t, rec, http.StatusInternalServerError, "INTERNAL_ERROR")

		var entry struct {
			Level     string `json:"level"`
			Msg       string `json:"msg"`
			Component string `json:"component"`
			TaskID    int64  `json:"task_id"`
			Error     string `json:"error"`
		}
		if err := json.Unmarshal(logBuf.Bytes(), &entry); err != nil {
			t.Fatalf("unmarshal log failed: %v; raw = %s", err, logBuf.String())
		}
		if entry.Level != "ERROR" || entry.Component != "handler" || entry.TaskID != 12 || entry.Error != "connection reset" {
			t.Errorf("unexpected structured log entry: %+v", entry)
		}
	})

	t.Run("请求已取消且返回对应Context错误时不输出ERROR日志", func(t *testing.T) {
		var logBuf bytes.Buffer
		logger := slog.New(slog.NewJSONHandler(&logBuf, nil))

		fake := newFakeTaskService(t)
		fake.getTaskByIDFn = func(ctx context.Context, id int64) (model.Task, error) {
			return model.Task{}, fmt.Errorf("aborted: %w", context.Canceled)
		}

		router := NewRouter(fake, newFakeDatabasePinger(t), logger)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		req := httptest.NewRequest(http.MethodGet, "/tasks/12", nil).WithContext(ctx)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		assertErrorResponse(t, rec, http.StatusInternalServerError, "INTERNAL_ERROR")
		if logBuf.Len() != 0 {
			t.Errorf("expected no error log on canceled request, got: %s", logBuf.String())
		}
	})
}
