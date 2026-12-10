package dto

type CreateTaskRequest struct {
	Title       string `json:"title" binding:"required,max=200"`
	Description string `json:"description" binding:"required"`
}

type ChangeStatusRequest struct {
	Status string `json:"status"`
}

type ChangeStatusOptimisticRequest struct {
	Status          string `json:"status"`
	ExpectedVersion int64  `json:"expected_version" binding:"required,gt=0"`
}
