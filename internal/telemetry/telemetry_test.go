package telemetry

import (
	"errors"
	"fmt"
	"testing"
)

type markedError struct{ user bool }

func (e markedError) Error() string   { return "Unknown command \"x\" for \"ast\"." }
func (e markedError) UserError() bool { return e.user }

func TestClassifyError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, ""},
		{"cobra unknown command", errors.New(`unknown command "x" for "ast"`), "user_error"},
		{"cobra unknown flag", errors.New("unknown flag: --x"), "user_error"},
		{"marked user error", markedError{user: true}, "user_error"},
		{"wrapped user error", fmt.Errorf("run: %w", markedError{user: true}), "user_error"},
		{"unmarked error", markedError{user: false}, "command_error"},
		{"other error", errors.New("server returned 500"), "command_error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyError(tc.err); got != tc.want {
				t.Errorf("classifyError() = %q, want %q", got, tc.want)
			}
		})
	}
}
