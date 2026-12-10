package cache

import "testing"

func TestTaskKey2(t *testing.T) {
	for _, tt := range []struct {
		id   int64
		want string
	}{
		{id: 42, want: "cloudtask:task:42:v2"},
		{id: 4294967296, want: "cloudtask:task:4294967296:v2"},
	} {
		if got := taskKey2(tt.id); got != tt.want {
			t.Errorf("taskKey2(%d) = %q, want %q", tt.id, got, tt.want)
		}
	}
}
