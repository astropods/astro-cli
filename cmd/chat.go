package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/astropods/astro-cli/internal/buildinfo"
	"github.com/astropods/astro-cli/internal/chatui"
	spec "github.com/astropods/astro-spec"
	"github.com/spf13/cobra"
)

// chatCommandName is the command's one name. It is provisional, so every
// mention of it, the MCP policy key included, reads this constant or the
// command's own path.
const chatCommandName = "chat"

// chatSilence is how long a turn may pass without any event, heartbeats
// included, before the command gives up on the connection. The sidecar sends
// heartbeats, so only a dead connection stays silent this long.
var chatSilence = 90 * time.Second

// chatReconnectDelay is the pause before the command reopens a dropped stream.
var chatReconnectDelay = time.Second

// chatWorkerPorts lists the ports a local chat UI worker may listen on.
var chatWorkerPorts = chatUIPorts

// chatHistoryPoll is how often the command reads the conversation while it
// waits for a turn whose stream it could not follow.
var chatHistoryPoll = time.Second

// chatContentStall is web chat's cap on a turn with no reply text, well above
// the sidecar's 5-minute idle reap.
var chatContentStall = 15 * time.Minute

// messageLimitReachedCode is the sidecar's error token for a conversation at
// its message cap. It arrives in the body's error field, not its code.
const messageLimitReachedCode = "message_limit_reached"

// errChatTurnEnded stops the stream reader once the turn's terminal event
// arrives.
var errChatTurnEnded = errors.New("turn ended")

var chatCmd = &cobra.Command{
	Use:   chatCommandName + " <prompt>",
	Short: "Send one message to a local or deployed agent and print its reply",
	Long: `Send one message to an agent and print its reply.

With no target flag, the message goes to the local agent of the current
directory, which ` + "`" + buildinfo.BinaryName + " project start`" + ` runs. It needs no sign-in.

With --name, --id or --env, the message goes to that deployed agent's web chat
as you, the signed-in person, so it reaches only agents whose web chat lets
you in.

On a terminal, the reply streams to stdout. Otherwise it prints once the agent
ends its turn, so stdout holds only the final reply, without text the agent
replaced. The command needs no terminal, so scripts and coding agents can run
it.

The conversation ID goes to stderr. To send a follow-up in the same
conversation, pass it with --conversation.

A turn that fails prints its reason on stderr and exits non-zero.`,
	Args: chatArgs,
	RunE: runChat,
}

func init() {
	rootCmd.AddCommand(chatCmd)
	addAgentTargetFlags(chatCmd)
	chatCmd.Flags().String("conversation", "", "Conversation to continue, from the ID an earlier chat printed")
}

func chatArgs(cmd *cobra.Command, args []string) error {
	if len(args) > 1 {
		return errChatOnePrompt(len(args))
	}
	if len(args) == 0 || strings.TrimSpace(args[0]) == "" {
		return errChatPromptRequired(cmd.CommandPath())
	}
	return nil
}

// chatTarget is where a turn's requests go: the messaging contract of one
// deployment, on astro-server or on a local chat UI worker.
type chatTarget struct {
	baseURL      string
	deploymentID string
	token        string // empty for the local worker, so no Authorization is sent
	label        string
	verbose      bool
}

func runChat(cmd *cobra.Command, args []string) error {
	target, err := resolveChatTarget(cmd)
	if err != nil {
		return err
	}
	return runChatTurn(cmd, target, flagString(cmd, "conversation"), args[0])
}

// resolveChatTarget picks the deployed agent a target flag names, or else the
// local agent of the current directory. It never falls back from one to the
// other.
func resolveChatTarget(cmd *cobra.Command) (chatTarget, error) {
	for _, flag := range agentTargetFlags {
		if flagString(cmd, flag) != "" {
			return resolveDeployedChatTarget(cmd)
		}
	}
	if flagString(cmd, "blueprint") != "" {
		return chatTarget{}, errChatBlueprintNeedsEnv()
	}
	return resolveLocalChatTarget(cmd)
}

func resolveDeployedChatTarget(cmd *cobra.Command) (chatTarget, error) {
	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return chatTarget{}, err
	}
	dep, err := resolveAgentTarget(cmd, at, verbose)
	if err != nil {
		return chatTarget{}, err
	}
	return chatTarget{baseURL: agentBaseURL(), deploymentID: dep.ID, token: at.Token, label: deploymentLabel(dep), verbose: verbose}, nil
}

// resolveLocalChatTarget finds the chat UI worker that serves the current
// directory's agent. The worker serves the same messaging contract as
// astro-server, for the one deployment chatui.LocalDeploymentID.
func resolveLocalChatTarget(cmd *cobra.Command) (chatTarget, error) {
	verbose, _ := cmd.Root().PersistentFlags().GetBool("verbose")
	specPath, err := resolveSpecPathFromCwd("")
	if err != nil {
		return chatTarget{}, errChatNoLocalSpec()
	}
	astroSpec, err := spec.ParseSpec(specPath)
	if err != nil {
		return chatTarget{}, err
	}
	// Send to the loopback address the health check reached, not to
	// localhost, which can resolve to another process on ::1.
	addr := findChatUIAddrs(chatWorkerPorts())[astroSpec.Name]
	if addr == "" {
		return chatTarget{}, errChatNoLocalWorker(astroSpec.Name)
	}
	return chatTarget{baseURL: "http://" + addr, deploymentID: chatui.LocalDeploymentID, label: astroSpec.Name, verbose: verbose}, nil
}

// runChatTurn sends prompt to target and prints the reply. It creates a
// conversation unless followUp names one.
func runChatTurn(cmd *cobra.Command, target chatTarget, followUp, prompt string) error {
	deployment := fmt.Sprintf("%s/api/v1/deployments/%s", target.baseURL, url.PathEscape(target.deploymentID))
	conversations := deployment + "/messaging/conversations"

	conversationID := followUp
	if conversationID == "" {
		var created struct {
			ConversationID string `json:"conversation_id"`
		}
		status, err := apiCall(cmd.Context(), http.MethodPost, conversations, nil, target.token, target.verbose, &created)
		if err != nil {
			return chatError(status, err, target.label, "")
		}
		if created.ConversationID == "" {
			return errChatNoConversation(target.label)
		}
		conversationID = created.ConversationID
	}
	conversation := conversations + "/" + url.PathEscape(conversationID)
	streamURL := conversation + "/stream"
	historyURL := deployment + "/chat/conversations/" + url.PathEscape(conversationID) + "?limit=1"

	ctx, cancel := context.WithCancel(cmd.Context())
	defer cancel()
	var silent atomic.Bool
	silence := time.AfterFunc(chatSilence, func() {
		silent.Store(true)
		cancel()
	})
	defer silence.Stop()
	var stalled atomic.Bool
	stall := time.AfterFunc(chatContentStall, func() {
		stalled.Store(true)
		cancel()
	})
	defer stall.Stop()

	// Open the stream before the send: a stream opened with no cursor gets only
	// live events, so a reply that starts before it opens would be lost.
	status, resp, err := apiStreamResponse(ctx, streamURL, target.token, nil, target.verbose)
	if err != nil {
		return chatError(status, err, target.label, followUp)
	}
	body := resp.Body
	status, err = apiCall(ctx, http.MethodPost, conversation+"/messages", map[string]string{"content": prompt}, target.token, target.verbose, nil)
	if err != nil {
		body.Close() //nolint:errcheck,gosec
		return chatError(status, err, target.label, followUp)
	}

	turn := &chatTurn{
		w:         cmd.OutOrStdout(),
		hold:      !stdoutIsTerminal(),
		lineStart: true,
		onEvent:   func() { silence.Reset(chatSilence) },
		onContent: func() { stall.Reset(chatContentStall) },
		reopen: func(lastID string) (io.ReadCloser, error) {
			headers := http.Header{}
			if lastID != "" {
				headers.Set("Last-Event-ID", lastID)
			}
			status, resp, err := apiStreamResponse(ctx, streamURL, target.token, headers, target.verbose)
			if err != nil {
				return nil, chatError(status, err, target.label, followUp)
			}
			return resp.Body, nil
		},
		history: func() (chatHistory, error) {
			var h chatHistory
			status, err := apiCall(ctx, http.MethodGet, historyURL, nil, target.token, target.verbose, &h)
			if err != nil {
				return h, chatError(status, err, target.label, followUp)
			}
			return h, nil
		},
	}
	err = turn.follow(ctx, body)
	turn.flush()
	fmt.Fprintln(cmd.ErrOrStderr(), msgChatConversation(conversationID)) //nolint:errcheck,gosec
	if err != nil && stalled.Load() {
		return errChatStalled(chatContentStall)
	}
	if err != nil && silent.Load() {
		return errChatSilent(chatSilence)
	}
	return err
}

// chatHistory is the newest page of a conversation, as the sidecar's chat
// API returns it.
type chatHistory struct {
	Messages []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"messages"`
	AssistantStreaming bool `json:"assistant_streaming"`
}

// chatTurn prints one turn's reply as its stream delivers it.
type chatTurn struct {
	w         io.Writer
	hold      bool // stdout is not a terminal: print the reply once the turn ends
	lineStart bool // nothing printed yet, or the last byte printed was a newline
	lastID    string
	reply     string // the reply since it last began again, printed or held
	begun     bool   // a chunk of this turn arrived
	resumed   bool   // the stream was reopened from a cursor
	finished  bool   // a finish the stream can't vouch for; follow checks history
	ended     bool
	err       error
	onEvent   func()
	onContent func()
	reopen    func(lastID string) (io.ReadCloser, error)
	history   func() (chatHistory, error)
}

// follow reads body until the turn ends. A stream that drops first reopens
// from the last event id it saw, so the sidecar resends what was missed.
//
// A finish before any chunk may not be this turn's. A stream opened with no
// cursor, as a follow-up's first stream is, gets a finish from the sidecar
// when the conversation's last message is the assistant's, which is the
// previous turn's until the send lands. That finish carries the previous
// turn's last id, and the stream can't resume from it: once this turn stores
// its first event, the sidecar answers that cursor with one more finish, past
// the turn's start. So the command leaves the stream and takes the whole
// reply from the conversation once the turn is over.
//
// A finish on a reopened stream may not end the turn either. The sidecar
// answers a cursor it can't replay with one finish that means "reload from
// history", so the command checks the conversation and prints what it lacks.
func (t *chatTurn) follow(ctx context.Context, body io.ReadCloser) error {
	for {
		err := readSSE(body, t.handle)
		body.Close() //nolint:errcheck,gosec
		if errors.Is(err, bufio.ErrTooLong) {
			return errChatEventTooLarge()
		}
		if t.finished && !t.ended {
			return t.replyFromHistory(ctx)
		}
		if t.ended {
			return t.err
		}
		// A stream that dropped before any event with an id has no cursor to
		// resume from, and a stream reopened without one would miss what was
		// sent in the gap.
		if t.lastID == "" {
			return t.replyFromHistory(ctx)
		}
		next, err := t.reconnect(ctx)
		if err != nil {
			return err
		}
		body = next
	}
}

// replyFromHistory reads the conversation until its turn is over, then
// prints the part of the reply not yet printed. Each read that finds the turn
// in flight counts as an event, so the silence timer ends the wait only when
// the server stops answering.
//
// The sidecar stores a turn that failed before any text as an empty assistant
// message, so a turn that ends with no reply fails.
func (t *chatTurn) replyFromHistory(ctx context.Context) error {
	stored := ""
	for {
		h, err := t.history()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		if !h.AssistantStreaming {
			n := len(h.Messages)
			if n == 0 || h.Messages[n-1].Role != "assistant" || h.Messages[n-1].Content == "" {
				return errChatTurnNoReply()
			}
			t.printRest(h.Messages[n-1].Content)
			return nil
		}
		if n := len(h.Messages); n > 0 && h.Messages[n-1].Role == "assistant" && h.Messages[n-1].Content != stored {
			stored = h.Messages[n-1].Content
			t.onContent()
		}
		t.onEvent()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(chatHistoryPoll):
		}
	}
}

// reconnect reopens the stream from the last event id. A network failure
// retries until the silence timer ends the turn; the server refusing the
// stream ends it now.
func (t *chatTurn) reconnect(ctx context.Context) (io.ReadCloser, error) {
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(chatReconnectDelay):
		}
		next, err := t.reopen(t.lastID)
		if err == nil {
			t.resumed = true
			return next, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var apiErr *apiError
		if errors.As(err, &apiErr) {
			return nil, err
		}
	}
}

func (t *chatTurn) handle(ev sseEvent) error {
	t.onEvent()
	if ev.ID != "" {
		t.lastID = ev.ID
	}
	switch ev.Event {
	case "chunk":
		var chunk struct {
			Content   string `json:"content"`
			ChunkType string `json:"chunk_type"`
		}
		if json.Unmarshal([]byte(ev.Data), &chunk) != nil {
			return nil
		}
		t.begun = true
		if chunk.Content != "" {
			t.onContent()
		}
		if chunk.ChunkType == "start" || chunk.ChunkType == "replace" {
			t.restart()
		}
		t.print(chunk.Content)
	case "finish":
		if !t.begun || t.resumed {
			t.finished = true
			return errChatTurnEnded
		}
		t.end(nil)
	case "error":
		var failure struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal([]byte(ev.Data), &failure)
		t.end(errChatTurnFailed(failure.Message))
	case "interaction":
		t.end(errChatNeedsWebChat())
	}
	if t.ended {
		return errChatTurnEnded
	}
	return nil
}

func (t *chatTurn) end(err error) {
	t.ended, t.err = true, err
}

func (t *chatTurn) print(s string) {
	if s == "" || t.ended {
		return
	}
	t.reply += s
	if t.hold {
		return
	}
	if _, err := io.WriteString(t.w, s); err != nil {
		t.end(err)
		return
	}
	t.lineStart = strings.HasSuffix(s, "\n")
}

// The sidecar's reply is the text after the last start or replace. Printed
// text can't be taken back, so a terminal gets a fresh line instead.
func (t *chatTurn) restart() {
	if !t.hold {
		t.endLine()
	}
	t.reply = ""
}

func (t *chatTurn) printRest(whole string) {
	if rest, ok := strings.CutPrefix(whole, t.reply); ok {
		t.print(rest)
		return
	}
	t.restart()
	t.print(whole)
}

func (t *chatTurn) flush() {
	if t.hold && t.reply != "" {
		io.WriteString(t.w, t.reply) //nolint:errcheck,gosec
		t.lineStart = strings.HasSuffix(t.reply, "\n")
	}
	t.endLine()
}

// endLine ends printed text with a newline, so the shell prompt or the next
// line of output starts on its own line.
func (t *chatTurn) endLine() {
	if t.lineStart {
		return
	}
	io.WriteString(t.w, "\n") //nolint:errcheck,gosec
	t.lineStart = true
}

// chatError explains a refused create, stream, send or history read. The
// sidecar's 403 and 424 carry no JSON body, so their status is all there is
// to go on.
func chatError(status int, err error, label, conversationID string) error {
	var apiErr *apiError
	if !errors.As(err, &apiErr) {
		return err
	}
	switch {
	case apiErr.Code == agentNotRunningCode:
		return errChatNotRunning(label)
	case apiErr.Message == messageLimitReachedCode:
		return errChatConversationFull()
	case status == http.StatusForbidden && !apiErr.isStructured():
		return errChatRefused(label)
	case status == http.StatusFailedDependency:
		return errChatConnecting(label)
	case status == http.StatusBadGateway:
		return errChatUnreachable(label)
	case conversationID != "" && status == http.StatusNotFound && !apiErr.isStructured():
		return errChatConversationNotFound(conversationID)
	}
	return err
}
