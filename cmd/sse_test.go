package cmd

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadSSE(t *testing.T) {
	cases := []struct {
		name   string
		stream string
		want   []sseEvent
	}{
		{name: "an unnamed event", stream: "data: {\"a\":1}\n\n", want: []sseEvent{{Data: `{"a":1}`}}},
		{name: "id, event and data", stream: "id: 7\nevent: chunk\ndata: x\n\n", want: []sseEvent{{ID: "7", Event: "chunk", Data: "x"}}},
		{name: "data lines join with newlines", stream: "data: one\ndata: two\n\n", want: []sseEvent{{Data: "one\ntwo"}}},
		{name: "a field may skip the space after its colon", stream: "event:status\ndata:{}\n\n", want: []sseEvent{{Event: "status", Data: "{}"}}},
		{name: "comments and events without data are skipped", stream: ": keepalive\n\nevent: ping\n\ndata: y\n\n", want: []sseEvent{{Data: "y"}}},
		{name: "an event cut off by the end of the stream is dropped", stream: "data: a\n\ndata: b\n", want: []sseEvent{{Data: "a"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got []sseEvent
			err := readSSE(strings.NewReader(tc.stream), func(ev sseEvent) error {
				got = append(got, ev)
				return nil
			})
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}

	t.Run("the callback's error stops the read", func(t *testing.T) {
		stop := errors.New("stop")
		calls := 0
		err := readSSE(strings.NewReader("data: a\n\ndata: b\n\n"), func(sseEvent) error {
			calls++
			return stop
		})
		require.ErrorIs(t, err, stop)
		assert.Equal(t, 1, calls)
	})
}
