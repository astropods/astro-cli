package cmd

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/huh"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// drive feeds msg to the model, then every message its commands produce, until
// the program would quit.
func drive(t *testing.T, m *promptModel, msg tea.Msg) {
	t.Helper()
	queue := []tea.Msg{msg}
	for steps := 0; len(queue) > 0 && steps < 50; steps++ {
		next := queue[0]
		queue = queue[1:]
		if _, quit := next.(tea.QuitMsg); quit {
			return
		}
		if batch, ok := next.(tea.BatchMsg); ok {
			for _, c := range batch {
				if c != nil {
					queue = append(queue, c())
				}
			}
			continue
		}
		_, cmd := m.Update(next)
		if cmd != nil {
			queue = append(queue, cmd())
		}
	}
}

func newPromptModel(t *testing.T) *promptModel {
	t.Helper()
	ok := false
	m := &promptModel{form: huh.NewForm(huh.NewGroup(huh.NewConfirm().Title("Sure?").Value(&ok))).
		WithTheme(cliHuhTheme()).WithKeyMap(promptKeyMap())}
	m.Init()
	return m
}

func TestPromptModelCancelHint(t *testing.T) {
	cases := []struct {
		name     string
		msg      tea.Msg
		state    huh.FormState
		wantHint bool
	}{
		{name: "shown while the form is being filled", msg: nil, state: huh.StateNormal, wantHint: true},
		{name: "gone once the form completes", msg: tea.KeyMsg{Type: tea.KeyEnter}, state: huh.StateCompleted, wantHint: false},
		{name: "gone once the form is aborted", msg: tea.KeyMsg{Type: tea.KeyEsc}, state: huh.StateAborted, wantHint: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newPromptModel(t)
			if tc.msg != nil {
				drive(t, m, tc.msg)
			}
			require.Equal(t, tc.state, m.form.State)

			if tc.wantHint {
				assert.Contains(t, m.View(), "esc cancel")
			} else {
				assert.Empty(t, m.View(), "the last frame must not leave the hint behind")
			}
		})
	}
}
