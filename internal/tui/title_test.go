package tui

import "testing"

func TestTitleFor(t *testing.T) {
	cases := []struct {
		st   uiState
		want string
	}{
		{stateIdle, "memorydb · ready"},
		{stateRunning, "memorydb · working"},
		{stateAwaitingPermission, "● memorydb · needs you"},
		{stateAwaitingAnswer, "● memorydb · needs you"},
		{stateAnsweringOther, "● memorydb · needs you"},
		{stateAwaitingPlan, "● memorydb · needs you"},
		{stateAwaitingConfirm, "● memorydb · needs you"},
		{stateAwaitingChoice, "● memorydb · needs you"},
	}
	for _, c := range cases {
		if got := titleFor(c.st, "memorydb"); got != c.want {
			t.Errorf("titleFor(%d) = %q, want %q", c.st, got, c.want)
		}
	}
	if got := titleFor(stateIdle, ""); got != "klaudia · ready" {
		t.Errorf("no project: %q", got)
	}
}
