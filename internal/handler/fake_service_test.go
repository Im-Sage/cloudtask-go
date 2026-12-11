package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Im-Sage/cloudtask-go/internal/model"
	"github.com/Im-Sage/cloudtask-go/internal/service"
	"github.com/jackc/pgx/v5/pgxpool"
)

// 编译期校验真实实现与 Fake 均满足消费端最小接口契约。
var (
	_ taskService    = (*service.TaskService)(nil)
	_ taskService    = (*fakeTaskService)(nil)
	_ databasePinger = (*pgxpool.Pool)(nil)
	_ databasePinger = (*fakeDatabasePinger)(nil)
)

var errUnexpectedFakeCall = errors.New("unexpected fake method call")

type createTaskCall struct {
	title       string
	description string
}

type getAllTasksCall struct {
	limit  int
	offset int
	status string
}

type updateTaskCall struct {
	id     int64
	title  string
	status string
}

type changeStatusCall struct {
	id        int64
	newStatus string
}

type changeStatusOptimisticCall struct {
	id              int64
	newStatus       string
	expectedVersion int64
}

type fakeTaskService struct {
	t *testing.T

	createTaskFn             func(ctx context.Context, title, description string) (model.Task, error)
	getTaskByIDFn            func(ctx context.Context, id int64) (model.Task, error)
	getAllTasksFn            func(ctx context.Context, limit, offset int, status string) ([]model.Task, error)
	updateTaskFn             func(ctx context.Context, id int64, title, status string) (model.Task, error)
	deleteTaskFn             func(ctx context.Context, id int64) error
	changeStatusFn           func(ctx context.Context, id int64, newStatus string) error
	changeStatusOptimisticFn func(ctx context.Context, id int64, newStatus string, expectedVersion int64) (model.Task, error)

	createCalls                 []createTaskCall
	getByIDCalls                []int64
	getAllCalls                 []getAllTasksCall
	updateCalls                 []updateTaskCall
	deleteCalls                 []int64
	changeStatusCalls           []changeStatusCall
	changeStatusOptimisticCalls []changeStatusOptimisticCall
}

func newFakeTaskService(t *testing.T) *fakeTaskService {
	t.Helper()
	return &fakeTaskService{t: t}
}

func (f *fakeTaskService) totalCalls() int {
	return len(f.createCalls) +
		len(f.getByIDCalls) +
		len(f.getAllCalls) +
		len(f.updateCalls) +
		len(f.deleteCalls) +
		len(f.changeStatusCalls) +
		len(f.changeStatusOptimisticCalls)
}

func (f *fakeTaskService) CreateTask(ctx context.Context, title, description string) (model.Task, error) {
	f.createCalls = append(f.createCalls, createTaskCall{title: title, description: description})
	if f.createTaskFn == nil {
		f.t.Helper()
		f.t.Errorf("unexpected call to CreateTask(title=%q, description=%q)", title, description)
		return model.Task{}, errUnexpectedFakeCall
	}
	return f.createTaskFn(ctx, title, description)
}

func (f *fakeTaskService) GetTaskByID(ctx context.Context, id int64) (model.Task, error) {
	f.getByIDCalls = append(f.getByIDCalls, id)
	if f.getTaskByIDFn == nil {
		f.t.Helper()
		f.t.Errorf("unexpected call to GetTaskByID(id=%d)", id)
		return model.Task{}, errUnexpectedFakeCall
	}
	return f.getTaskByIDFn(ctx, id)
}

func (f *fakeTaskService) GetAllTasks(ctx context.Context, limit, offset int, status string) ([]model.Task, error) {
	f.getAllCalls = append(f.getAllCalls, getAllTasksCall{limit: limit, offset: offset, status: status})
	if f.getAllTasksFn == nil {
		f.t.Helper()
		f.t.Errorf("unexpected call to GetAllTasks(limit=%d, offset=%d, status=%q)", limit, offset, status)
		return nil, errUnexpectedFakeCall
	}
	return f.getAllTasksFn(ctx, limit, offset, status)
}

func (f *fakeTaskService) UpdateTask(ctx context.Context, id int64, title, status string) (model.Task, error) {
	f.updateCalls = append(f.updateCalls, updateTaskCall{id: id, title: title, status: status})
	if f.updateTaskFn == nil {
		f.t.Helper()
		f.t.Errorf("unexpected call to UpdateTask(id=%d, title=%q, status=%q)", id, title, status)
		return model.Task{}, errUnexpectedFakeCall
	}
	return f.updateTaskFn(ctx, id, title, status)
}

func (f *fakeTaskService) DeleteTask(ctx context.Context, id int64) error {
	f.deleteCalls = append(f.deleteCalls, id)
	if f.deleteTaskFn == nil {
		f.t.Helper()
		f.t.Errorf("unexpected call to DeleteTask(id=%d)", id)
		return errUnexpectedFakeCall
	}
	return f.deleteTaskFn(ctx, id)
}

func (f *fakeTaskService) ChangeStatus(ctx context.Context, id int64, newStatus string) error {
	f.changeStatusCalls = append(f.changeStatusCalls, changeStatusCall{id: id, newStatus: newStatus})
	if f.changeStatusFn == nil {
		f.t.Helper()
		f.t.Errorf("unexpected call to ChangeStatus(id=%d, newStatus=%q)", id, newStatus)
		return errUnexpectedFakeCall
	}
	return f.changeStatusFn(ctx, id, newStatus)
}

func (f *fakeTaskService) ChangeStatusOptimistic(ctx context.Context, id int64, newStatus string, expectedVersion int64) (model.Task, error) {
	f.changeStatusOptimisticCalls = append(f.changeStatusOptimisticCalls, changeStatusOptimisticCall{
		id:              id,
		newStatus:       newStatus,
		expectedVersion: expectedVersion,
	})
	if f.changeStatusOptimisticFn == nil {
		f.t.Helper()
		f.t.Errorf("unexpected call to ChangeStatusOptimistic(id=%d, newStatus=%q, expectedVersion=%d)", id, newStatus, expectedVersion)
		return model.Task{}, errUnexpectedFakeCall
	}
	return f.changeStatusOptimisticFn(ctx, id, newStatus, expectedVersion)
}

type pingCall struct {
	deadline    time.Time
	hasDeadline bool
}

type fakeDatabasePinger struct {
	t      *testing.T
	pingFn func(ctx context.Context) error
	calls  []pingCall
}

func newFakeDatabasePinger(t *testing.T) *fakeDatabasePinger {
	t.Helper()
	return &fakeDatabasePinger{t: t}
}

func (f *fakeDatabasePinger) Ping(ctx context.Context) error {
	deadline, hasDeadline := ctx.Deadline()
	f.calls = append(f.calls, pingCall{deadline: deadline, hasDeadline: hasDeadline})
	if f.pingFn == nil {
		f.t.Helper()
		f.t.Errorf("unexpected call to Ping")
		return errUnexpectedFakeCall
	}
	return f.pingFn(ctx)
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func performRequest(router http.Handler, method, target, body string) *httptest.ResponseRecorder {
	var bodyReader io.Reader
	if body != "" {
		bodyReader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, bodyReader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func assertJSONContentType(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	ct := rec.Header().Get("Content-Type")
	if !strings.Contains(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
}

type errorEnvelope struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func assertErrorResponse(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int, wantCode string) {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("status = %d, want %d; body = %s", rec.Code, wantStatus, rec.Body.String())
	}
	assertJSONContentType(t, rec)

	var resp errorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal error response failed: %v; body = %s", err, rec.Body.String())
	}
	if resp.Error.Code != wantCode {
		t.Errorf("error.code = %q, want %q", resp.Error.Code, wantCode)
	}
	if strings.TrimSpace(resp.Error.Message) == "" {
		t.Errorf("error.message is empty, body = %s", rec.Body.String())
	}
}

func assertTaskEqual(t *testing.T, got, want model.Task) {
	t.Helper()
	if got.ID != want.ID ||
		got.Title != want.Title ||
		got.Description != want.Description ||
		got.Status != want.Status ||
		got.Version != want.Version ||
		!got.CreatedAt.Equal(want.CreatedAt) ||
		!got.UpdatedAt.Equal(want.UpdatedAt) {
		t.Errorf("task = %+v, want %+v", got, want)
	}
}
