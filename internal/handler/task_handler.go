package handler

import (
	// "encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"

	"github.com/Im-Sage/cloudtask-go/internal/dto"
	"github.com/Im-Sage/cloudtask-go/internal/repository"
	"github.com/Im-Sage/cloudtask-go/internal/service"
	"github.com/gin-gonic/gin"
)

// 解析请求、调用业务、返回响应

type TaskHandler struct {
	taskService *service.TaskService
	logger      *slog.Logger
}

func NewTaskHandler(taskService *service.TaskService, loggers ...*slog.Logger) *TaskHandler {
	logger := slog.Default()
	if len(loggers) > 0 && loggers[0] != nil {
		logger = loggers[0]
	}
	return &TaskHandler{taskService: taskService, logger: logger.With("component", "handler")}
}

func (h *TaskHandler) logInternalError(c *gin.Context, message string, err error, attrs ...any) {
	ctx := c.Request.Context()
	if requestErr := ctx.Err(); requestErr != nil && errors.Is(err, requestErr) {
		return
	}
	h.logger.ErrorContext(ctx, message, append(attrs, "error", err)...)
}

func (h *TaskHandler) GetTaskByID(
	c *gin.Context,
) {
	idStr := c.Param("id")
	idInt, err := strconv.ParseInt(idStr, 10, 64)
	if idInt <= 0 || err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_ID", "任务 ID 必须是正整数")
		// c.JSON(http.StatusBadRequest, gin.H{"error":"Invalid ID"})
		return
	}

	task, err := h.taskService.GetTaskByID(c.Request.Context(), idInt)

	if errors.Is(err, repository.ErrTaskNotFound) {
		writeError(c, http.StatusNotFound, "TASK_NOT_FOUND", "任务不存在")
		// c.JSON(http.StatusNotFound, gin.H{"error":"任务不存在"})
		return
	}

	if errors.Is(err, repository.ErrRateLimited) {
		writeError(c, http.StatusTooManyRequests,
			"RATE_LIMITED", "请求过于频繁，请稍后重试")
		return
	}

	if err != nil {
		h.logInternalError(c, "查询任务失败", err, "task_id", idInt)
		writeError(c, http.StatusInternalServerError, "INTERNAL_ERROR", "内部错误")
		// c.JSON(http.StatusInternalServerError, gin.H{"error":"错误"})
		return
	}

	c.JSON(http.StatusOK, task)

	// w.Header().Set("Content-Type", "application/json; charset=utf-8")
	// w.WriteHeader(http.StatusOK)

	// if err := json.NewEncoder(w).Encode(task); err != nil {
	// 	log.Printf("编码任务响应失败: %v", err)
	// }
}

func (h *TaskHandler) GetAllTasks(
	c *gin.Context,
) {
	// offset = (页码 - 1) * limit
	limitStr := c.DefaultQuery("limit", "10")
	offsetStr := c.DefaultQuery("offset", "0")
	status := c.DefaultQuery("status", "pending")

	statuses := []string{"pending", "in_progress", "completed"}

	limit, err := strconv.Atoi(limitStr)
	if limit <= 0 || limit > 100 || err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_LIMIT", "limit必须是1-100的整数")
		return
	}

	offset, err := strconv.Atoi(offsetStr)
	if offset < 0 || err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_OFFSET", "offset必须是非负整数")
		return
	}

	if !slices.Contains(statuses, status) {
		writeError(c, http.StatusBadRequest, "INVALID_STATUS", "status必须为('pending','in_progress','completed')")
		return
	}

	tasks, err := h.taskService.GetAllTasks(c.Request.Context(), limit, offset, status)
	if err != nil {
		h.logInternalError(c, "查询任务列表失败", err, "status", status, "limit", limit, "offset", offset)
		writeError(c, http.StatusInternalServerError, "INTERNAL_ERROR", "内部错误")
		// http.Error(w, "错误", http.StatusInternalServerError)
		return
	}

	c.JSON(http.StatusOK, tasks)
	// w.Header().Set("Content-Type", "application/json; charset=utf-8")
	// w.WriteHeader(http.StatusOK)

	// if err := json.NewEncoder(w).Encode(tasks); err != nil {
	// 	log.Printf("编码任务响应失败: %v", err)
	// }
}

func (h *TaskHandler) CreateTask(
	c *gin.Context,
) {
	var req dto.CreateTaskRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "创建内容无效")
		return
	}

	// if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
	// 	http.Error(w, "请求 JSON 无效", http.StatusBadRequest)
	// 	return
	// }
	task, err := h.taskService.CreateTask(
		c.Request.Context(),
		req.Title,
		req.Description,
	)
	if errors.Is(err, service.ErrInvalidTitle) {
		writeError(c, http.StatusBadRequest, "INVALID_TITLE", "无效的标题")
		return
	}
	if errors.Is(err, service.ErrInvalidDescription) {
		writeError(c, http.StatusBadRequest, "INVALID_DESCRIPTION", "无效的描述")
		return
	}
	if err != nil {
		h.logInternalError(c, "创建任务失败", err)
		writeError(c, http.StatusInternalServerError, "INTERNAL_ERROR", "内部错误")
		// http.Error(w, "错误", http.StatusInternalServerError)
		return
	}

	c.JSON(http.StatusCreated, task)

	// w.Header().Set("Content-Type", "application/json; charset=utf-8")
	// w.WriteHeader(http.StatusCreated)

	// if err := json.NewEncoder(w).Encode(task); err != nil {
	// 	log.Printf("编码新任务响应失败: %v", err)
	// }
}

func (h *TaskHandler) DeleteTask(
	c *gin.Context,
) {
	idStr := c.Param("id")
	idInt, err := strconv.ParseInt(idStr, 10, 64)
	if idInt <= 0 || err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_ID", "任务 ID 必须是正整数")
		// http.Error(w, "Invalid ID", http.StatusBadRequest)
		return
	}
	err = h.taskService.DeleteTask(c.Request.Context(), idInt)
	if errors.Is(err, repository.ErrTaskNotFound) {
		writeError(c, http.StatusNotFound, "TASK_NOT_FOUND", "任务不存在")
		// http.Error(w, "任务不存在", http.StatusNotFound)
		return
	}
	if err != nil {
		h.logInternalError(c, "删除任务失败", err, "task_id", idInt)
		writeError(c, http.StatusInternalServerError, "INTERNAL_ERROR", "内部错误")
		// http.Error(w, "服务器内部错误", http.StatusInternalServerError)
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "删除成功"})
	// w.WriteHeader(http.StatusNoContent)
}

func (h *TaskHandler) UpdateTask(
	c *gin.Context,
) {
	// 要更新的内容在c中，把要更新的内容放在req中
	var req dto.UpdateTaskRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "更新内容无效")
		return
	}

	// if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
	// 	http.Error(w, "请求JSON无效",  http.StatusBadRequest)
	// 	return
	// }

	idStr := c.Param("id")
	idInt, err := strconv.ParseInt(idStr, 10, 64)
	if idInt <= 0 || err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_ID", "任务 ID 必须是正整数")
		// http.Error(w, "Invalid ID", http.StatusBadRequest)
		return
	}

	task, err := h.taskService.UpdateTask(c.Request.Context(), idInt, req.Title, req.Status)
	if errors.Is(err, repository.ErrTaskNotFound) {
		writeError(c, http.StatusNotFound, "TASK_NOT_FOUND", "任务不存在")
		// http.Error(w, "任务不存在", http.StatusNotFound)
		return
	}
	if errors.Is(err, service.ErrInvalidStatus) {
		writeError(c, http.StatusBadRequest, "INVALID_STATUS", "无效的状态值")
		// http.Error(w, "无效的状态值", http.StatusBadRequest)
		return
	}
	if errors.Is(err, service.ErrInvalidTitle) {
		writeError(c, http.StatusBadRequest, "INVALID_TITLE", "无效的标题")
		// http.Error(w, "无效的标题", http.StatusBadRequest)
		return
	}
	if err != nil {
		h.logInternalError(c, "更新任务失败", err, "task_id", idInt, "status", req.Status)
		writeError(c, http.StatusInternalServerError, "INTERNAL_ERROR", "内部错误")
		// http.Error(w, "服务器内部错误", http.StatusInternalServerError)
		return
	}

	c.JSON(http.StatusOK, task)
	// w.Header().Set("Content-Type", "application/json; charset=utf-8")
	// w.WriteHeader(http.StatusOK)

	// if err := json.NewEncoder(w).Encode(task); err != nil {
	// 	log.Printf("编码新任务响应失败: %v", err)
	// }
}

func (h *TaskHandler) ChangeStatus(c *gin.Context) {
	// 接收路径参数
	idStr := c.Param("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || id <= 0 {
		writeError(c, http.StatusBadRequest, "INVALID_ID", "任务 ID 必须是正整数")
		return
	}
	// 获取status
	var req dto.ChangeStatusRequest

	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "请求参数有问题")
		return
	}
	newStatus := req.Status
	err = h.taskService.ChangeStatus(c.Request.Context(), id, newStatus)

	if errors.Is(err, service.ErrInvalidStatus) {
		writeError(c, http.StatusBadRequest, "INVALID_STATUS", "无效的状态值")
		// http.Error(w, "无效的状态值", http.StatusBadRequest)
		return
	}

	if errors.Is(err, repository.ErrTaskNotFound) {
		writeError(c, http.StatusNotFound, "TASK_NOT_FOUND", "找不到任务")
		return
	}

	if err != nil {
		h.logInternalError(c, "修改任务状态失败", err, "task_id", id, "status", newStatus)
		writeError(c, http.StatusInternalServerError, "INTERNAL_ERROR", "内部错误")
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "更新成功"})
}

func (h *TaskHandler) ChangeStatusOptimistic(c *gin.Context) {
	// 接收路径参数
	idStr := c.Param("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || id <= 0 {
		writeError(c, http.StatusBadRequest, "INVALID_ID", "任务 ID 必须是正整数")
		return
	}
	// 获取status
	var req dto.ChangeStatusOptimisticRequest

	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "请求参数有问题")
		return
	}
	newStatus := req.Status
	expectedVersion := req.ExpectedVersion
	task, err := h.taskService.ChangeStatusOptimistic(
		c.Request.Context(),
		id, newStatus,
		expectedVersion,
	)

	if errors.Is(err, repository.ErrVersionConflict) {
		writeError(c, http.StatusConflict, "TASK_VERSION_CONFLICT", "任务状态冲突")
		return
	}

	if errors.Is(err, service.ErrInvalidStatus) {
		writeError(c, http.StatusBadRequest, "INVALID_STATUS", "无效的状态值")
		// http.Error(w, "无效的状态值", http.StatusBadRequest)
		return
	}

	if errors.Is(err, repository.ErrTaskNotFound) {
		writeError(c, http.StatusNotFound, "TASK_NOT_FOUND", "找不到任务")
		return
	}

	if err != nil {
		h.logInternalError(c, "按版本修改任务状态失败", err, "task_id", id, "status", newStatus)
		writeError(c, http.StatusInternalServerError, "INTERNAL_ERROR", "内部错误")
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"message": "更新成功",
		"data":    task,
	})
}
