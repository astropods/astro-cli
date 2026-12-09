package cmd

import (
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

	"github.com/spf13/cobra"
)

// agentChatSilence is how long a turn may pass without any event, heartbeats
// included, before the command gives up on the connection. The sidecar sends
// heartbeats, so only a dead connection stays silent this long.
var agentChatSilence = 90 * time.Second

// agentChatReconnectDelay is the pause before the command reopens a dropped
// stream.
var agentChatReconnectDelay = time.Second

// messageLimitReachedCode is the sidecar's error token for a conversation at
// its message cap. It arrives in the body's error field, not its code.
const messageLimitReachedCode = "message_limit_reached"

// errAgentChatTurnEnded stops the stream reader once the turn's terminal event
// arrives.
var errAgentChatTurnEnded = errors.New("turn ended")

var agentChatCmd = &cobra.Command{
	Use:   "chat <prompt>",
	Short: "Send one message to a deployed agent and print its reply",
	Long: `Send one message to a deployed agent and print its reply.

The message goes to the agent's web chat as you, the signed-in person, so it
reaches only agents whose web chat lets you in. The reply streams to stdout,
and the command exits when the agent ends its turn. It needs no terminal, so
scripts and coding agents can run it.

The conversation ID goes to stderr. To send a follow-up in the same
conversation, pass it with --conversation.

A turn that fails prints its reason on stderr and exits non-zero.`,
	Args: agentChatArgs,
	RunE: runAgentChat,
}

func init() {
	registerAgentTargetFlags(agentChatCmd)
	agentChatCmd.Flags().String("conversation", "", "Conversation to continue, from the ID an earlier chat printed")
}

func agentChatArgs(_ *cobra.Command, args []string) error {
	if len(args) > 1 {
		return errAgentChatOnePrompt(len(args))
	}
	if len(args) == 0 || strings.TrimSpace(args[0]) == "" {
		return errAgentChatPromptRequired()
	}
	return nil
}

func runAgentChat(cmd *cobra.Command, args []string) error {
	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}
	dep, err := resolveAgentTarget(cmd, at, verbose)
	if err != nil {
		return err
	}
	label := deploymentLabel(dep)
	followUp := flagString(cmd, "conversation")
	conversations := fmt.Sprintf("%s/api/v1/deployments/%s/messaging/conversations", agentBaseURL(), url.PathEscape(dep.ID))

	conversationID := followUp
	if conversationID == "" {
		var created struct {
			ConversationID string `json:"conversation_id"`
		}
		status, err := apiCall(cmd.Context(), http.MethodPost, conversations, nil, at.Token, verbose, &created)
		if err != nil {
			return agentChatError(status, err, label, "")
		}
		if created.ConversationID == "" {
			return errAgentChatNoConversation(label)
		}
		conversationID = created.ConversationID
	}
	conversation := conversations + "/" + url.PathEscape(conversationID)
	streamURL := conversation + "/stream"

	ctx, cancel := context.WithCancel(cmd.Context())
	defer cancel()
	var silent atomic.Bool
	silence := time.AfterFunc(agentChatSilence, func() {
		silent.Store(true)
		cancel()
	})
	defer silence.Stop()

	// Open the stream before the send: a fresh stream replays nothing, so a
	// reply that starts before it opens would be lost.
	status, resp, err := apiStreamResponse(ctx, streamURL, at.Token, nil, verbose)
	if err != nil {
		return agentChatError(status, err, label, followUp)
	}
	body := resp.Body
	status, err = apiCall(ctx, http.MethodPost, conversation+"/messages", map[string]string{"content": args[0]}, at.Token, verbose, nil)
	if err != nil {
		body.Close() //nolint:errcheck,gosec
		return agentChatError(status, err, label, followUp)
	}

	turn := &agentChatTurn{w: cmd.OutOrStdout(), lineStart: true, onEvent: func() { silence.Reset(agentChatSilence) }}
	reopen := func(lastID string) (io.ReadCloser, error) {
		headers := http.Header{}
		if lastID != "" {
			headers.Set("Last-Event-ID", lastID)
		}
		status, resp, err := apiStreamResponse(ctx, streamURL, at.Token, headers, verbose)
		if err != nil {
			return nil, agentChatError(status, err, label, followUp)
		}
		return resp.Body, nil
	}
	err = turn.follow(ctx, body, reopen)
	turn.endLine()
	fmt.Fprintln(cmd.ErrOrStderr(), msgAgentChatConversation(conversationID)) //nolint:errcheck,gosec
	if err != nil && silent.Load() {
		return errAgentChatSilent(agentChatSilence)
	}
	return err
}

// agentChatTurn prints one turn's reply as its stream delivers it.
type agentChatTurn struct {
	w         io.Writer
	lineStart bool // nothing printed yet, or the last byte printed was a newline
	lastID    string
	ended     bool
	err       error
	onEvent   func()
}

// follow reads body until the turn ends. A stream that drops first reopens
// from the last event id it saw, so the sidecar resends what was missed.
func (t *agentChatTurn) follow(ctx context.Context, body io.ReadCloser, reopen func(lastID string) (io.ReadCloser, error)) error {
	for {
		readSSE(body, t.handle) //nolint:errcheck,gosec // a read error is a dropped stream, which reopens below
		body.Close()            //nolint:errcheck,gosec
		if t.ended {
			return t.err
		}
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(agentChatReconnectDelay):
			}
			next, err := reopen(t.lastID)
			if err == nil {
				body = next
				break
			}
			// A network failure retries until the silence timer ends the turn;
			// the server refusing the stream ends it now.
			if ctx.Err() != nil {
				return ctx.Err()
			}
			var apiErr *apiError
			if errors.As(err, &apiErr) {
				return err
			}
		}
	}
}

func (t *agentChatTurn) handle(ev sseEvent) error {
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
		// A start or a replace begins the reply again. Printed text can't be
		// taken back, so the new text starts on a fresh line.
		if chunk.ChunkType == "start" || chunk.ChunkType == "replace" {
			t.endLine()
		}
		t.print(chunk.Content)
	case "finish":
		t.end(nil)
	case "error":
		var failure struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal([]byte(ev.Data), &failure)
		t.end(errAgentChatTurnFailed(failure.Message))
	case "interaction":
		t.end(errAgentChatNeedsWebChat())
	}
	if t.ended {
		return errAgentChatTurnEnded
	}
	return nil
}

func (t *agentChatTurn) end(err error) {
	t.ended, t.err = true, err
}

func (t *agentChatTurn) print(s string) {
	if s == "" || t.ended {
		return
	}
	if _, err := io.WriteString(t.w, s); err != nil {
		t.end(err)
		return
	}
	t.lineStart = strings.HasSuffix(s, "\n")
}

// endLine ends printed text with a newline, so the shell prompt or the next
// line of output starts on its own line.
func (t *agentChatTurn) endLine() {
	if t.lineStart {
		return
	}
	io.WriteString(t.w, "\n") //nolint:errcheck,gosec
	t.lineStart = true
}

// agentChatError explains a refused create, stream or send. The sidecar's 403
// and 424 carry no JSON body, so their status is all there is to go on.
func agentChatError(status int, err error, label, conversationID string) error {
	var apiErr *apiError
	if !errors.As(err, &apiErr) {
		return err
	}
	switch {
	case apiErr.Code == agentNotRunningCode:
		return errAgentChatNotRunning(label)
	case apiErr.Message == messageLimitReachedCode:
		return errAgentChatConversationFull()
	case status == http.StatusForbidden && !apiErr.isStructured():
		return errAgentChatRefused(label)
	case status == http.StatusFailedDependency:
		return errAgentChatConnecting(label)
	case conversationID != "" && status == http.StatusNotFound && !apiErr.isStructured():
		return errAgentChatConversationNotFound(conversationID)
	}
	return err
}
