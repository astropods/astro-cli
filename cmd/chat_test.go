package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/astropods/astro-cli/internal/chatui"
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

func chatConnected() string {
	return chatSSE("", "connected", map[string]any{"type": "connected"})
}

// chatTestServer plays the messaging contract of one deployment, as
// astro-server or the local chat UI worker serves it.
type chatTestServer struct {
	deploymentID string // dep-abc-123 when empty
	agent        string // what the worker's health check names; my-agent when empty

	createStatus int
	createBody   string
	streamStatus int
	streamBody   string
	sendStatus   int
	sendBody     string
	// streams is what each successive stream connection writes before it
	// closes. The last entry repeats; holdLast keeps the last one open.
	streams   []string
	holdLast  bool
	heartbeat time.Duration // interval of heartbeats on a held stream
	// histories is what each successive read of the conversation returns.
	// The last entry repeats.
	histories []chatHistory

	mu             sync.Mutex
	calls          []string
	authorizations []string
	sent           map[string]any
	lastEventIDs   []string
}

func (s *chatTestServer) record(r *http.Request, call string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, call)
	s.authorizations = append(s.authorizations, r.Header.Get("Authorization"))
}

func (s *chatTestServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	dep := s.deploymentID
	if dep == "" {
		dep = "dep-abc-123"
	}
	conv := "/api/v1/deployments/" + dep + "/messaging/conversations"
	history := "/api/v1/deployments/" + dep + "/chat/conversations/"
	switch {
	case r.URL.Path == chatui.HealthPath:
		agent := s.agent
		if agent == "" {
			agent = "my-agent"
		}
		jsonHandler(http.StatusOK, map[string]any{"ok": true, "agent": agent})(w, r)
	case r.URL.Path == "/api/v1/deployments":
		jsonHandler(http.StatusOK, map[string]any{
			"deployments": []any{map[string]any{"id": "dep-abc-123", "name": "my-agent", "display_name": "my-agent", "status": "active"}},
			"count":       1,
		})(w, r)
	case r.Method == http.MethodPost && r.URL.Path == conv:
		s.record(r, "create")
		writeChatResponse(w, s.createStatus, s.createBody, `{"conversation_id":"`+chatTestConversation+`","created_at":"2026-12-09T10:00:00Z"}`)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, conv+"/") && strings.HasSuffix(r.URL.Path, "/stream"):
		s.record(r, "stream")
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
			s.holdOpen(w, r)
		}
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, conv+"/") && strings.HasSuffix(r.URL.Path, "/messages"):
		s.record(r, "send")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.mu.Lock()
		s.sent = body
		s.mu.Unlock()
		writeChatResponse(w, s.sendStatus, s.sendBody, `{"message_id":"msg-1","timestamp":"2026-12-09T10:00:00Z"}`)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, history):
		s.record(r, "history")
		s.mu.Lock()
		n := 0
		for _, c := range s.calls {
			if c == "history" {
				n++
			}
		}
		h := s.histories[min(n-1, len(s.histories)-1)]
		s.mu.Unlock()
		jsonHandler(http.StatusOK, h)(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (s *chatTestServer) holdOpen(w http.ResponseWriter, r *http.Request) {
	if s.heartbeat == 0 {
		<-r.Context().Done()
		return
	}
	tick := time.NewTicker(s.heartbeat)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
			fmt.Fprint(w, chatSSE("", "heartbeat", map[string]any{"type": "heartbeat"}))
			w.(http.Flusher).Flush()
		}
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

func chatHistoryOf(streaming bool, roleContent ...string) chatHistory {
	var h chatHistory
	h.AssistantStreaming = streaming
	for i := 0; i+1 < len(roleContent); i += 2 {
		h.Messages = append(h.Messages, struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		}{Role: roleContent[i], Content: roleContent[i+1]})
	}
	return h
}

// useChatSpec runs the test in a directory whose spec names agent.
func useChatSpec(t *testing.T, agent string) {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "astropods.yml"), []byte("spec: package/v1\nname: "+agent+"\nagent:\n  image: "+agent+":latest\n"), 0o600))
	t.Chdir(dir)
}

// useChatWorker points the local worker search at handler alone, as a chat UI
// worker on loopback.
func useChatWorker(t *testing.T, handler http.Handler) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	require.NoError(t, err)
	p, err := strconv.Atoi(port)
	require.NoError(t, err)
	useChatWorkerPorts(t, p)
}

func useChatWorkerPorts(t *testing.T, ports ...int) {
	t.Helper()
	prev := chatWorkerPorts
	chatWorkerPorts = func() []int { return ports }
	t.Cleanup(func() { chatWorkerPorts = prev })
}

type chatRun struct {
	local        bool
	conversation string
	terminal     bool          // stdout is a terminal
	stall        time.Duration // zero keeps 15 minutes
	poll         time.Duration // zero polls with no pause
}

func runChatTest(t *testing.T, srv *chatTestServer, run chatRun, prompt string) (string, string, error) {
	t.Helper()
	if run.local {
		// Signed in, so a local turn that sent a token would show it.
		setupAgentTest(t, http.NotFoundHandler())
		srv.deploymentID = chatui.LocalDeploymentID
		useChatSpec(t, "my-agent")
		useChatWorker(t, srv)
	} else {
		setupAgentTest(t, srv)
		setAgentTargetName(t, chatCmd, "my-agent")
	}
	if run.conversation != "" {
		require.NoError(t, chatCmd.Flags().Set("conversation", run.conversation))
		t.Cleanup(func() { _ = chatCmd.Flags().Set("conversation", "") })
	}
	silence, delay, poll, stall, terminal := chatSilence, chatReconnectDelay, chatHistoryPoll, chatContentStall, stdoutIsTerminal
	chatSilence, chatReconnectDelay, chatHistoryPoll = 2*time.Second, 0, run.poll
	if run.stall != 0 {
		chatContentStall = run.stall
	}
	stdoutIsTerminal = func() bool { return run.terminal }
	t.Cleanup(func() {
		chatSilence, chatReconnectDelay, chatHistoryPoll, chatContentStall, stdoutIsTerminal = silence, delay, poll, stall, terminal
	})

	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	chatCmd.SetOut(out)
	chatCmd.SetErr(errOut)
	t.Cleanup(func() { chatCmd.SetOut(nil); chatCmd.SetErr(nil) })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	chatCmd.SetContext(ctx)

	err := runChat(chatCmd, []string{prompt})
	return out.String(), errOut.String(), err
}

func TestChat(t *testing.T) {
	hello := chatChunk("1", "start", "") + chatChunk("2", "delta", "Hel") + chatChunk("3", "delta", "lo") + chatChunk("4", "end", "")
	conversationLine := msgChatConversation(chatTestConversation) + "\n"

	cases := []struct {
		name         string
		srv          *chatTestServer
		run          chatRun
		wantCalls    []string
		wantOut      string
		wantErrOut   string
		wantErr      error
		wantEventIDs []string
	}{
		{
			name:       "creates, streams, then sends, and prints only the reply",
			srv:        &chatTestServer{streams: []string{chatConnected() + hello + chatFinish("5")}},
			wantCalls:  []string{"create", "stream", "send"},
			wantOut:    "Hello\n",
			wantErrOut: conversationLine,
		},
		{
			name:       "with no target flag, the local agent of this directory answers",
			srv:        &chatTestServer{streams: []string{chatConnected() + hello + chatFinish("5")}},
			run:        chatRun{local: true},
			wantCalls:  []string{"create", "stream", "send"},
			wantOut:    "Hello\n",
			wantErrOut: conversationLine,
		},
		{
			name:       "--conversation continues it without a create",
			srv:        &chatTestServer{streams: []string{hello + chatFinish("5")}},
			run:        chatRun{conversation: chatTestConversation},
			wantCalls:  []string{"stream", "send"},
			wantOut:    "Hello\n",
			wantErrOut: conversationLine,
		},
		{
			// As the sidecar does: the fresh stream's finish carries the last
			// turn's id, and once this turn has begun, a resume from that id is
			// answered with a finish past the turn's start.
			name: "a follow-up's early finish from the last turn does not end this one or cut its reply",
			srv: &chatTestServer{
				streams: []string{chatConnected() + chatFinish("7"), chatConnected() + chatFinish("9"), chatChunk("10", "delta", "lo") + chatFinish("11")},
				histories: []chatHistory{
					chatHistoryOf(true, "assistant", "Earlier reply", "user", "Say hello"),
					chatHistoryOf(true, "assistant", "Earlier reply", "user", "Say hello"),
					chatHistoryOf(false, "user", "Say hello", "assistant", "Hello"),
				},
			},
			run:          chatRun{conversation: chatTestConversation},
			wantCalls:    []string{"stream", "send", "history", "history", "history"},
			wantOut:      "Hello\n",
			wantErrOut:   conversationLine,
			wantEventIDs: []string{""},
		},
		{
			name: "a finish before any chunk of a turn that is over prints the reply from history",
			srv: &chatTestServer{
				streams:   []string{chatConnected() + chatFinish("12")},
				histories: []chatHistory{chatHistoryOf(false, "user", "Say hello", "assistant", "Hello from history")},
			},
			run:        chatRun{conversation: chatTestConversation},
			wantCalls:  []string{"stream", "send", "history"},
			wantOut:    "Hello from history\n",
			wantErrOut: conversationLine,
		},
		{
			name:       "a reply that ends in a newline gets no second one",
			srv:        &chatTestServer{streams: []string{chatChunk("1", "delta", "Done.\n") + chatFinish("2")}},
			wantCalls:  []string{"create", "stream", "send"},
			wantOut:    "Done.\n",
			wantErrOut: conversationLine,
		},
		{
			name:       "on a terminal, a start after printed text starts a fresh line",
			srv:        &chatTestServer{streams: []string{chatChunk("1", "delta", "Looking") + chatChunk("2", "start", "Found it") + chatFinish("3")}},
			run:        chatRun{terminal: true},
			wantCalls:  []string{"create", "stream", "send"},
			wantOut:    "Looking\nFound it\n",
			wantErrOut: conversationLine,
		},
		{
			name:       "off a terminal, a start drops the text before it",
			srv:        &chatTestServer{streams: []string{chatChunk("1", "delta", "Looking") + chatChunk("2", "start", "Found it") + chatFinish("3")}},
			wantCalls:  []string{"create", "stream", "send"},
			wantOut:    "Found it\n",
			wantErrOut: conversationLine,
		},
		{
			name:       "on a terminal, a replace after printed text starts a fresh line",
			srv:        &chatTestServer{streams: []string{chatChunk("1", "delta", "draft") + chatChunk("2", "replace", "final") + chatFinish("3")}},
			run:        chatRun{terminal: true},
			wantCalls:  []string{"create", "stream", "send"},
			wantOut:    "draft\nfinal\n",
			wantErrOut: conversationLine,
		},
		{
			name:       "off a terminal, a replace drops the draft",
			srv:        &chatTestServer{streams: []string{chatChunk("1", "delta", "draft") + chatChunk("2", "replace", "final") + chatFinish("3")}},
			wantCalls:  []string{"create", "stream", "send"},
			wantOut:    "final\n",
			wantErrOut: conversationLine,
		},
		{
			name:       "an error event fails with its message",
			srv:        &chatTestServer{streams: []string{chatChunk("1", "delta", "Partial") + chatSSE("2", "error", map[string]any{"type": "error", "message": "The agent stopped responding.", "retryable": true})}},
			wantCalls:  []string{"create", "stream", "send"},
			wantOut:    "Partial\n",
			wantErrOut: conversationLine,
			wantErr:    errChatTurnFailed("The agent stopped responding."),
		},
		{
			name:       "an interaction fails, since only web chat can show it",
			srv:        &chatTestServer{streams: []string{chatSSE("1", "interaction", map[string]any{"type": "interaction"})}},
			wantCalls:  []string{"create", "stream", "send"},
			wantErrOut: conversationLine,
			wantErr:    errChatNeedsWebChat(),
		},
		{
			name: "a stream dropped before finish reconnects from the last event id, then checks its finish against history",
			srv: &chatTestServer{
				streams:   []string{chatChunk("1", "delta", "Hel") + chatChunk("2", "delta", "lo"), chatChunk("3", "delta", " there") + chatFinish("4")},
				histories: []chatHistory{chatHistoryOf(false, "user", "Say hello", "assistant", "Hello there")},
			},
			wantCalls:    []string{"create", "stream", "send", "stream", "history"},
			wantOut:      "Hello there\n",
			wantErrOut:   conversationLine,
			wantEventIDs: []string{"", "2"},
		},
		{
			// As the sidecar does when it can't replay a resume cursor: one finish
			// that means "reload from history".
			name: "a finish on a reopened stream prints the rest of the reply from history",
			srv: &chatTestServer{
				streams:   []string{chatConnected() + chatChunk("1", "delta", "Hel") + chatChunk("2", "delta", "lo"), chatConnected() + chatFinish("900")},
				histories: []chatHistory{chatHistoryOf(false, "user", "Say hello", "assistant", "Hello there, this is the whole reply")},
			},
			wantCalls:    []string{"create", "stream", "send", "stream", "history"},
			wantOut:      "Hello there, this is the whole reply\n",
			wantErrOut:   conversationLine,
			wantEventIDs: []string{"", "2"},
		},
		{
			name: "on a terminal, a reply in history that does not start with the printed text prints whole on a fresh line",
			srv: &chatTestServer{
				streams:   []string{chatChunk("1", "delta", "draft"), chatFinish("900")},
				histories: []chatHistory{chatHistoryOf(false, "user", "Say hello", "assistant", "final")},
			},
			run:          chatRun{terminal: true},
			wantCalls:    []string{"create", "stream", "send", "stream", "history"},
			wantOut:      "draft\nfinal\n",
			wantErrOut:   conversationLine,
			wantEventIDs: []string{"", "1"},
		},
		{
			name: "off a terminal, a reply in history that does not start with the held text replaces it",
			srv: &chatTestServer{
				streams:   []string{chatChunk("1", "delta", "draft"), chatFinish("900")},
				histories: []chatHistory{chatHistoryOf(false, "user", "Say hello", "assistant", "final")},
			},
			wantCalls:    []string{"create", "stream", "send", "stream", "history"},
			wantOut:      "final\n",
			wantErrOut:   conversationLine,
			wantEventIDs: []string{"", "1"},
		},
		{
			// The sidecar stores a turn that failed before any text as an empty
			// assistant message (FinalizeTerminal).
			name: "a turn history shows ending with an empty reply fails",
			srv: &chatTestServer{
				streams:   []string{chatConnected() + chatFinish("7")},
				histories: []chatHistory{chatHistoryOf(true, "user", "Say hello"), chatHistoryOf(false, "user", "Say hello", "assistant", "")},
			},
			run:        chatRun{conversation: chatTestConversation},
			wantCalls:  []string{"stream", "send", "history", "history"},
			wantErrOut: conversationLine,
			wantErr:    errChatTurnNoReply(),
		},
		{
			name: "a stream dropped before any event id takes the reply from history, not a cursorless reopen",
			srv: &chatTestServer{
				streams:   []string{chatConnected(), chatChunk("2", "delta", "lo") + chatFinish("3")},
				histories: []chatHistory{chatHistoryOf(true, "user", "Say hello"), chatHistoryOf(false, "user", "Say hello", "assistant", "Hello")},
			},
			wantCalls:    []string{"create", "stream", "send", "history", "history"},
			wantOut:      "Hello\n",
			wantErrOut:   conversationLine,
			wantEventIDs: []string{""},
		},
		{
			name:       "an event over the reader's limit fails and names it, with no reconnect",
			srv:        &chatTestServer{streams: []string{chatChunk("1", "delta", strings.Repeat("x", 1<<20))}},
			wantCalls:  []string{"create", "stream", "send"},
			wantErrOut: conversationLine,
			wantErr:    errChatEventTooLarge(),
		},
		{
			name:       "a stream with no events at all gives up after the silence window",
			srv:        &chatTestServer{streams: []string{""}, holdLast: true},
			wantCalls:  []string{"create", "stream", "send"},
			wantErrOut: conversationLine,
			wantErr:    errChatSilent(2 * time.Second),
		},
		{
			name:      "an agent that is not running says so",
			srv:       &chatTestServer{createStatus: http.StatusNotFound, createBody: `{"error":"messaging endpoint unavailable","code":"AGENT_NOT_RUNNING"}`},
			wantCalls: []string{"create"},
			wantErr:   errChatNotRunning("my-agent"),
		},
		{
			name:      "the sidecar's plain 403 says web chat access refused you",
			srv:       &chatTestServer{streamStatus: http.StatusForbidden, streamBody: "Forbidden\n"},
			wantCalls: []string{"create", "stream"},
			wantErr:   errChatRefused("my-agent"),
		},
		{
			name:      "a 424 says the agent is still connecting",
			srv:       &chatTestServer{streams: []string{""}, holdLast: true, sendStatus: http.StatusFailedDependency, sendBody: "agent unavailable\n"},
			wantCalls: []string{"create", "stream", "send"},
			wantErr:   errChatConnecting("my-agent"),
		},
		{
			name:      "astro-server's 502 says the agent's chat is unreachable",
			srv:       &chatTestServer{createStatus: http.StatusBadGateway, createBody: `{"error":"failed to reach messaging"}`},
			wantCalls: []string{"create"},
			wantErr:   errChatUnreachable("my-agent"),
		},
		{
			name:      "the local worker's plain 502 says the agent's chat is unreachable",
			srv:       &chatTestServer{createStatus: http.StatusBadGateway, createBody: "messaging sidecar unreachable\n"},
			run:       chatRun{local: true},
			wantCalls: []string{"create"},
			wantErr:   errChatUnreachable("my-agent"),
		},
		{
			name:      "a full conversation says to start a new one",
			srv:       &chatTestServer{streams: []string{""}, holdLast: true, sendStatus: http.StatusConflict, sendBody: `{"error":"message_limit_reached","error_description":"conversation message limit reached; start a new chat"}`},
			run:       chatRun{conversation: chatTestConversation},
			wantCalls: []string{"stream", "send"},
			wantErr:   errChatConversationFull(),
		},
		{
			name:      "a conversation that is not yours says so",
			srv:       &chatTestServer{streams: []string{""}, holdLast: true, sendStatus: http.StatusNotFound, sendBody: "conversation not found\n"},
			run:       chatRun{conversation: "someone-elses"},
			wantCalls: []string{"stream", "send"},
			wantErr:   errChatConversationNotFound("someone-elses"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, errOut, err := runChatTest(t, tc.srv, tc.run, "Say hello")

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
			for _, auth := range tc.srv.authorizations {
				if tc.run.local {
					assert.Empty(t, auth, "a local turn sends no Authorization")
				} else {
					assert.NotEmpty(t, auth, "a deployed turn is sent as the signed-in person")
				}
			}
		})
	}
}

// History reads here are timed, so unlike TestChat this asserts no call count.
func TestChatStallWindowCountsOnlyReplyText(t *testing.T) {
	const stall = 300 * time.Millisecond
	growing := []chatHistory{
		chatHistoryOf(true, "user", "Say hello", "assistant", "O"),
		chatHistoryOf(true, "user", "Say hello", "assistant", "On"),
		chatHistoryOf(true, "user", "Say hello", "assistant", "One"),
		chatHistoryOf(false, "user", "Say hello", "assistant", "One reply"),
	}
	cases := []struct {
		name    string
		srv     *chatTestServer
		run     chatRun
		wantOut string
		wantErr error
	}{
		{
			name:    "a stream that sends only heartbeats gives up",
			srv:     &chatTestServer{streams: []string{chatConnected()}, holdLast: true, heartbeat: 50 * time.Millisecond},
			run:     chatRun{stall: stall},
			wantErr: errChatStalled(stall),
		},
		{
			name: "a history that shows the turn in flight with no reply text gives up",
			srv: &chatTestServer{
				streams:   []string{chatConnected() + chatFinish("7")},
				histories: []chatHistory{chatHistoryOf(true, "user", "Say hello")},
			},
			run:     chatRun{conversation: chatTestConversation, stall: stall, poll: 50 * time.Millisecond},
			wantErr: errChatStalled(stall),
		},
		{
			name: "a history whose reply keeps growing past the window does not give up",
			srv: &chatTestServer{
				streams:   []string{chatConnected() + chatFinish("7")},
				histories: growing,
			},
			run:     chatRun{conversation: chatTestConversation, stall: stall, poll: stall / 2},
			wantOut: "One reply\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, _, err := runChatTest(t, tc.srv, tc.run, "Say hello")

			if tc.wantErr != nil {
				require.Error(t, err)
				assert.EqualError(t, err, tc.wantErr.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.wantOut, out)
		})
	}
}

// --blueprint only narrows --env, so on its own it picks no agent, local or
// deployed, and the command fails before any request.
func TestChatBlueprintWithoutEnvFails(t *testing.T) {
	setupAgentTest(t, http.NotFoundHandler())
	require.NoError(t, chatCmd.Flags().Set("blueprint", "my-agent"))
	t.Cleanup(func() { _ = chatCmd.Flags().Set("blueprint", "") })

	_, err := resolveChatTarget(chatCmd)
	assert.Equal(t, errChatBlueprintNeedsEnv(), err)
}

// A turn with no target flag goes only to a local worker: with none to find,
// it fails before any request and never falls back to a deployed agent.
func TestChatWithNoLocalAgentFailsBeforeAnyRequest(t *testing.T) {
	cases := []struct {
		name    string
		spec    bool
		worker  string // the agent a running worker serves; none when empty
		wantErr error
	}{
		{name: "no spec in this directory", wantErr: errChatNoLocalSpec()},
		{name: "no running worker", spec: true, wantErr: errChatNoLocalWorker("my-agent")},
		{name: "a worker for another agent only", spec: true, worker: "other-agent", wantErr: errChatNoLocalWorker("my-agent")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var requests []string
			count := func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != chatui.HealthPath {
						mu.Lock()
						requests = append(requests, r.URL.Path)
						mu.Unlock()
					}
					next.ServeHTTP(w, r)
				})
			}
			setupAgentTest(t, count(&chatTestServer{}))
			if tc.spec {
				useChatSpec(t, "my-agent")
			} else {
				t.Chdir(t.TempDir())
			}
			if tc.worker != "" {
				useChatWorker(t, count(&chatTestServer{deploymentID: chatui.LocalDeploymentID, agent: tc.worker}))
			} else {
				closed, err := net.Listen("tcp", "127.0.0.1:0")
				require.NoError(t, err)
				port := closed.Addr().(*net.TCPAddr).Port
				require.NoError(t, closed.Close())
				useChatWorkerPorts(t, port)
			}
			chatCmd.SetContext(context.Background())

			err := runChat(chatCmd, []string{"Say hello"})

			require.Error(t, err)
			assert.EqualError(t, err, tc.wantErr.Error())
			assert.Empty(t, requests, "no request reaches a deployed agent or a worker")
		})
	}
}

func TestChatPromptIsRequired(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		wantErr error
	}{
		{name: "missing prompt", args: []string{chatCommandName, "--name", "my-agent"}, wantErr: errChatPromptRequired(chatCmd.CommandPath())},
		{name: "empty prompt", args: []string{chatCommandName, "--name", "my-agent", ""}, wantErr: errChatPromptRequired(chatCmd.CommandPath())},
		{name: "blank prompt", args: []string{chatCommandName, "--name", "my-agent", "  "}, wantErr: errChatPromptRequired(chatCmd.CommandPath())},
		{name: "an unquoted prompt", args: []string{chatCommandName, "--name", "my-agent", "say", "hello"}, wantErr: errChatOnePrompt(2)},
		{name: "missing prompt for the local agent", args: []string{chatCommandName}, wantErr: errChatPromptRequired(chatCmd.CommandPath())},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			setupAgentTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				http.NotFound(w, r)
			}))
			t.Cleanup(func() { _ = chatCmd.Flags().Set("name", "") })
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
