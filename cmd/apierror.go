package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

// billingSuspendedCode is the server's code for an account the consumption gate
// refused. It arrives with 402 from astro-server and with 403 from the registry,
// so the code rather than the status is what identifies it.
const billingSuspendedCode = "BILLING_SUSPENDED"

const authorizationDeniedCode = "AUTHORIZATION_DENIED"

// agentNotRunningCode marks the 404 the chat proxies send for a deployment
// that is not active, so it has no sidecar to forward to.
const agentNotRunningCode = "AGENT_NOT_RUNNING"

// resourceUnavailableCode marks a 404 whose error is the server's concealment
// sentence: the resource is missing, or the caller can't see it.
const resourceUnavailableCode = "RESOURCE_UNAVAILABLE"

// Billing actions the server names. Each maps to a different thing the reader
// has to do, and getting it wrong sends an account with a working card to add
// one it already has.
const (
	billingActionAddCard        = "add_card"
	billingActionUpdateCard     = "update_card"
	billingActionContactSupport = "contact_support"
)

// exitCodeBillingSuspended is the process exit code for a refused-for-billing
// command. A script that retries on failure has to be able to tell "the server
// was busy" from "this account cannot run anything until someone pays".
const exitCodeBillingSuspended = 3

// apiError is a non-2xx response from the server. The structured fields are
// present only when the server sends them; an older server, a proxy error page,
// or any non-JSON body leaves them empty and Error() falls back to the raw text.
type apiError struct {
	StatusCode int
	Code       string
	Reason     string
	Action     string
	Message    string
	Details    string
	Body       string
	// FirewallID is set when the body is the firewall's error page rather than
	// the server's answer: the request stopped at the firewall in front of the
	// server. It is the ID the firewall gives the request, for support to find
	// it by.
	FirewallID string
}

// firewallIDPattern finds the request ID on the firewall's HTML error page. The
// firewall is Cloudflare, whose block and 5xx pages read
// "Cloudflare Ray ID: <strong>a6a6879f1e5141ef</strong>".
//
// Its challenge page ("Just a moment...") has no such label, only the ID in
// inline script, so it isn't recognized and its HTML is shown as is. The
// cf-ray and cf-mitigated response headers would identify it, but
// newAPIError only sees the status and body.
var firewallIDPattern = regexp.MustCompile(`Cloudflare Ray ID:\s*(?:<[^>]*>\s*)*([0-9a-f]{8,})`)

// newAPIError builds the error for a non-2xx response. It never fails: a body it
// cannot parse is carried through verbatim, because a CLI that swallowed an
// unrecognized error would leave the user with a status code and nothing else.
func newAPIError(statusCode int, body []byte) *apiError {
	e := &apiError{StatusCode: statusCode, Body: strings.TrimSpace(string(body))}
	var parsed struct {
		Error   string `json:"error"`
		Code    string `json:"code"`
		Reason  string `json:"reason"`
		Action  string `json:"action"`
		Details string `json:"details"`
	}
	if err := json.Unmarshal(body, &parsed); err == nil {
		e.Message, e.Code, e.Reason, e.Action, e.Details = parsed.Error, parsed.Code, parsed.Reason, parsed.Action, parsed.Details
	} else if m := firewallIDPattern.FindSubmatch(body); m != nil {
		e.FirewallID = string(m[1])
	}
	return e
}

// isFirewallBlock reports a 403 from the firewall: the request never
// reached the server, so it says nothing about the caller's permissions.
func (e *apiError) isFirewallBlock() bool {
	return e != nil && e.FirewallID != "" && e.StatusCode == http.StatusForbidden
}

// isBillingSuspended reports whether the account was refused for billing.
func (e *apiError) isBillingSuspended() bool {
	return e != nil && e.Code == billingSuspendedCode
}

func (e *apiError) isAuthorizationDenied() bool {
	return e != nil && e.Code == authorizationDeniedCode
}

// deniedAction reports the permission the server refused, or "" when the
// error is not a permission refusal.
func (e *apiError) deniedAction() string {
	if !e.isAuthorizationDenied() {
		return ""
	}
	return e.Action
}

// isAuthorizationDenial reports whether err is the server refusing a
// permission, so a status branch does not read it as another 403.
func isAuthorizationDenial(err error) bool {
	var apiErr *apiError
	return errors.As(err, &apiErr) && apiErr.isAuthorizationDenied()
}

// isNotFound reports a 404 the command may explain itself. A concealed 404
// already carries the server's sentence, which names what may be hidden.
func isNotFound(status int, err error) bool {
	return status == http.StatusNotFound && !isConcealed(err)
}

// isConcealed reports whether err is the server's concealed 404.
func isConcealed(err error) bool {
	var apiErr *apiError
	return errors.As(err, &apiErr) && apiErr.Code == resourceUnavailableCode
}

func (e *apiError) isStructured() bool {
	return e != nil && e.Code != ""
}

func (e *apiError) Error() string {
	if e.isBillingSuspended() {
		return e.billingMessage()
	}
	if e.isStructured() {
		if detail := e.detailSentence(); detail != "" {
			return detail
		}
	}
	if e.FirewallID != "" {
		return msgFirewallRefusal(e.StatusCode, e.FirewallID)
	}
	// An uncoded body keeps the shape scripts match: its details are often a
	// raw Go error and its error a bare token, neither a sentence on its own.
	return fmt.Sprintf("server returned status %d: %s", e.StatusCode, e.Body)
}

// billingMessage renders the refusal as something a person can act on: what
// happened, and the one command or page that fixes it.
//
// The server supplies the sentence, so the CLI adds the next step rather than
// composing its own explanation. A build that cannot name the action still
// prints the server's own words instead of the JSON.
func (e *apiError) billingMessage() string {
	var b strings.Builder
	b.WriteString(colorRed + "Billing: this account is suspended" + colorReset)
	if detail := e.detailSentence(); detail != "" {
		b.WriteString("\n\n  " + detail)
	}
	if next := billingNextStep(e.Action); next != "" {
		b.WriteString("\n\n  " + next)
	}
	return b.String()
}

// detailSentence prefers the server's explanation, falling back to its short
// error string.
func (e *apiError) detailSentence() string {
	if e.Details != "" {
		return e.Details
	}
	return e.Message
}

func (e *apiError) summary() string {
	if detail := e.detailSentence(); detail != "" {
		return detail
	}
	if json.Valid([]byte(e.Body)) || e.FirewallID != "" {
		return "" // the firewall's page is a whole HTML document; -v prints it
	}
	return e.Body
}

// billingNextStep names where the fix happens. An unrecognized action returns
// nothing rather than guessing, because the wrong instruction is worse than the
// server's sentence on its own.
func billingNextStep(action string) string {
	switch action {
	case billingActionAddCard, billingActionUpdateCard:
		return "Manage billing at " + colorBold + "https://astropod.ai/settings/billing" + colorReset
	case billingActionContactSupport:
		return "Contact support to continue."
	default:
		return ""
	}
}
