CREATE INDEX IF NOT EXISTS idx_tasks_status_id ON tasks (status, id DESC);
