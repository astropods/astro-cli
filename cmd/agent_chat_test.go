package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const chatTestConversation = "conv-123"

// chatSSE frames one SSE event the way the messaging sidecar writes it.
func chatSSE(id, event string, data any) string {
	b, _ := json.Marshal(data)
	var s strings.Builder
	if id != "" {
		fmt.Fprintf(&s, "id: %s\n", id)
	}
	fmt.Fprintf(&s, "event: %s\ndata: %s\n\n", event, b)
	return s.String()
}

func chatChunk(id, chunkType, content string) string {
	return chatSSE(id, "chunk", map[string]any{"type": "chunk", "chunk_type": chunkType, "content": content})
}

func chatFinish(id string) string {
	return chatSSE(id, "finish", map[string]any{"type": "finish"})
}

// chatTestServer plays astro-server and the messaging sidecar behind it.
type chatTestServer struct {
	createStatus int
	createBody   string
	streamStatus int
	streamBody   string
	sendStatus   int
	sendBody     string
	// streams is what each successive stream connection writes before it
	// closes. The last entry repeats; holdLast keeps the last one open.
	streams  []string
	holdLast bool

	mu           sync.Mutex
	calls        []string
	sent         map[string]any
	lastEventIDs []string
}

func (s *chatTestServer) record(call string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, call)
}

func (s *chatTestServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	conv := "/api/v1/deployments/dep-abc-123/messaging/conversations"
	switch {
	case r.URL.Path == "/api/v1/deployments":
		jsonHandler(http.StatusOK, map[string]any{
			"deployments": []any{map[string]any{"id": "dep-abc-123", "name": "my-agent", "display_name": "my-agent", "status": "active"}},
			"count":       1,
		})(w, r)
	case r.Method == http.MethodPost && r.URL.Path == conv:
		s.record("create")
		writeChatResponse(w, s.createStatus, s.createBody, `{"conversation_id":"`+chatTestConversation+`","created_at":"2026-12-09T10:00:00Z"}`)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, conv+"/") && strings.HasSuffix(r.URL.Path, "/stream"):
		s.record("stream")
		s.mu.Lock()
		n := len(s.lastEventIDs)
		s.lastEventIDs = append(s.lastEventIDs, r.Header.Get("Last-Event-ID"))
		s.mu.Unlock()
		if s.streamStatus != 0 && s.streamStatus != http.StatusOK {
			writeChatResponse(w, s.streamStatus, s.streamBody, "")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		last := n >= len(s.streams)-1
		if len(s.streams) > 0 {
			fmt.Fprint(w, s.streams[min(n, len(s.streams)-1)])
			w.(http.Flusher).Flush()
		}
		if last && s.holdLast {
			<-r.Context().Done()
		}
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, conv+"/") && strings.HasSuffix(r.URL.Path, "/messages"):
		s.record("send")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.mu.Lock()
		s.sent = body
		s.mu.Unlock()
		writeChatResponse(w, s.sendStatus, s.sendBody, `{"message_id":"msg-1","timestamp":"2026-12-09T10:00:00Z"}`)
	default:
		http.NotFound(w, r)
	}
}

// writeChatResponse writes body with status, or fallback with 200 when no
// status is set. A body that is not JSON goes out as plain text, as the
// sidecar's own refusals do.
func writeChatResponse(w http.ResponseWriter, status int, body, fallback string) {
	if status == 0 {
		status, body = http.StatusOK, fallback
	}
	if json.Valid([]byte(body)) {
		w.Header().Set("Content-Type", "application/json")
	} else {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	}
	w.WriteHeader(status)
	io.WriteString(w, body) //nolint:errcheck
}

func runChatTest(t *testing.T, srv *chatTestServer, conversation string, prompt string) (string, string, error) {
	t.Helper()
	setupAgentTest(t, srv)
	setAgentTargetName(t, agentChatCmd, "my-agent")
	if conversation != "" {
		require.NoError(t, agentChatCmd.Flags().Set("conversation", conversation))
		t.Cleanup(func() { _ = agentChatCmd.Flags().Set("conversation", "") })
	}
	silence, delay := agentChatSilence, agentChatReconnectDelay
	agentChatSilence, agentChatReconnectDelay = 2*time.Second, 0
	t.Cleanup(func() { agentChatSilence, agentChatReconnectDelay = silence, delay })

	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	agentChatCmd.SetOut(out)
	agentChatCmd.SetErr(errOut)
	t.Cleanup(func() { agentChatCmd.SetOut(nil); agentChatCmd.SetErr(nil) })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	agentChatCmd.SetContext(ctx)

	err := runAgentChat(agentChatCmd, []string{prompt})
	return out.String(), errOut.String(), err
}

func TestAgentChat(t *testing.T) {
	hello := chatChunk("1", "start", "") + chatChunk("2", "delta", "Hel") + chatChunk("3", "delta", "lo") + chatChunk("4", "end", "")
	conversationLine := msgAgentChatConversation(chatTestConversation) + "\n"

	cases := []struct {
		name         string
		srv          *chatTestServer
		conversation string
		wantCalls    []string
		wantOut      string
		wantErrOut   string
		wantErr      error
		wantEventIDs []string
	}{
		{
			name:       "creates, streams, then sends, and prints only the reply",
			srv:        &chatTestServer{streams: []string{chatSSE("", "connected", map[string]any{"type": "connected"}) + hello + chatFinish("5")}},
			wantCalls:  []string{"create", "stream", "send"},
			wantOut:    "Hello\n",
			wantErrOut: conversationLine,
		},
		{
			name:         "--conversation continues it without a create",
			srv:          &chatTestServer{streams: []string{hello + chatFinish("5")}},
			conversation: chatTestConversation,
			wantCalls:    []string{"stream", "send"},
			wantOut:      "Hello\n",
			wantErrOut:   conversationLine,
		},
		{
			name:       "a reply that ends in a newline gets no second one",
			srv:        &chatTestServer{streams: []string{chatChunk("1", "delta", "Done.\n") + chatFinish("2")}},
			wantCalls:  []string{"create", "stream", "send"},
			wantOut:    "Done.\n",
			wantErrOut: conversationLine,
		},
		{
			name:       "a start after printed text starts a fresh line",
			srv:        &chatTestServer{streams: []string{chatChunk("1", "delta", "Looking") + chatChunk("2", "start", "Found it") + chatFinish("3")}},
			wantCalls:  []string{"create", "stream", "send"},
			wantOut:    "Looking\nFound it\n",
			wantErrOut: conversationLine,
		},
		{
			name:       "a replace after printed text starts a fresh line",
			srv:        &chatTestServer{streams: []string{chatChunk("1", "delta", "draft") + chatChunk("2", "replace", "final") + chatFinish("3")}},
			wantCalls:  []string{"create", "stream", "send"},
			wantOut:    "draft\nfinal\n",
			wantErrOut: conversationLine,
		},
		{
			name:       "an error event fails with its message",
			srv:        &chatTestServer{streams: []string{chatChunk("1", "delta", "Partial") + chatSSE("2", "error", map[string]any{"type": "error", "message": "The agent stopped responding.", "retryable": true})}},
			wantCalls:  []string{"create", "stream", "send"},
			wantOut:    "Partial\n",
			wantErrOut: conversationLine,
			wantErr:    errAgentChatTurnFailed("The agent stopped responding."),
		},
		{
			name:       "an interaction fails, since only web chat can show it",
			srv:        &chatTestServer{streams: []string{chatSSE("1", "interaction", map[string]any{"type": "interaction"})}},
			wantCalls:  []string{"create", "stream", "send"},
			wantErrOut: conversationLine,
			wantErr:    errAgentChatNeedsWebChat(),
		},
		{
			name:         "a stream dropped before finish reconnects from the last event id",
			srv:          &chatTestServer{streams: []string{chatChunk("1", "delta", "Hel") + chatChunk("2", "delta", "lo"), chatChunk("3", "delta", " there") + chatFinish("4")}},
			wantCalls:    []string{"create", "stream", "send", "stream"},
			wantOut:      "Hello there\n",
			wantErrOut:   conversationLine,
			wantEventIDs: []string{"", "2"},
		},
		{
			name:       "a stream with no events at all gives up after the silence window",
			srv:        &chatTestServer{streams: []string{""}, holdLast: true},
			wantCalls:  []string{"create", "stream", "send"},
			wantErrOut: conversationLine,
			wantErr:    errAgentChatSilent(2 * time.Second),
		},
		{
			name:      "an agent that is not running says so",
			srv:       &chatTestServer{createStatus: http.StatusNotFound, createBody: `{"error":"messaging endpoint unavailable","code":"AGENT_NOT_RUNNING"}`},
			wantCalls: []string{"create"},
			wantErr:   errAgentChatNotRunning("my-agent"),
		},
		{
			name:      "the sidecar's plain 403 says web chat access refused you",
			srv:       &chatTestServer{streamStatus: http.StatusForbidden, streamBody: "Forbidden\n"},
			wantCalls: []string{"create", "stream"},
			wantErr:   errAgentChatRefused("my-agent"),
		},
		{
			name:      "a 424 says the agent is still connecting",
			srv:       &chatTestServer{streams: []string{""}, holdLast: true, sendStatus: http.StatusFailedDependency, sendBody: "agent unavailable\n"},
			wantCalls: []string{"create", "stream", "send"},
			wantErr:   errAgentChatConnecting("my-agent"),
		},
		{
			name:         "a full conversation says to start a new one",
			srv:          &chatTestServer{streams: []string{""}, holdLast: true, sendStatus: http.StatusConflict, sendBody: `{"error":"message_limit_reached","error_description":"conversation message limit reached; start a new chat"}`},
			conversation: chatTestConversation,
			wantCalls:    []string{"stream", "send"},
			wantErr:      errAgentChatConversationFull(),
		},
		{
			name:         "a conversation that is not yours says so",
			srv:          &chatTestServer{streams: []string{""}, holdLast: true, sendStatus: http.StatusNotFound, sendBody: "conversation not found\n"},
			conversation: "someone-elses",
			wantCalls:    []string{"stream", "send"},
			wantErr:      errAgentChatConversationNotFound("someone-elses"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, errOut, err := runChatTest(t, tc.srv, tc.conversation, "Say hello")

			if tc.wantErr != nil {
				require.Error(t, err)
				assert.EqualError(t, err, tc.wantErr.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.wantOut, out, "stdout holds the reply and nothing else")
			assert.Equal(t, tc.wantErrOut, errOut)
			assert.Equal(t, tc.wantCalls, tc.srv.calls)
			if slices.Contains(tc.srv.calls, "send") {
				assert.Equal(t, map[string]any{"content": "Say hello"}, tc.srv.sent)
			}
			if tc.wantEventIDs != nil {
				assert.Equal(t, tc.wantEventIDs, tc.srv.lastEventIDs)
			}
		})
	}
}

func TestAgentChatPromptIsRequired(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		wantErr error
	}{
		{name: "missing prompt", args: []string{"agent", "chat", "--name", "my-agent"}, wantErr: errAgentChatPromptRequired()},
		{name: "empty prompt", args: []string{"agent", "chat", "--name", "my-agent", ""}, wantErr: errAgentChatPromptRequired()},
		{name: "blank prompt", args: []string{"agent", "chat", "--name", "my-agent", "  "}, wantErr: errAgentChatPromptRequired()},
		{name: "an unquoted prompt", args: []string{"agent", "chat", "--name", "my-agent", "say", "hello"}, wantErr: errAgentChatOnePrompt(2)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			setupAgentTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				http.NotFound(w, r)
			}))
			t.Cleanup(func() { _ = agentChatCmd.Flags().Set("name", "") })
			rootCmd.SetOut(&bytes.Buffer{})
			rootCmd.SetErr(&bytes.Buffer{})
			rootCmd.SetArgs(tc.args)
			t.Cleanup(func() {
				rootCmd.SetOut(nil)
				rootCmd.SetErr(nil)
				rootCmd.SetArgs(nil)
			})

			err := rootCmd.Execute()

			require.Error(t, err)
			assert.EqualError(t, err, tc.wantErr.Error())
			assert.Zero(t, requests, "a bad prompt fails before any request")
		})
	}
}
