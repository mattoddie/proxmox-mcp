package tools

// Confirmations: tools that destroy data (a guest, a disk, a snapshot, a backup) ask the
// user directly through the MCP client (form elicitation) before going ahead, so the check doesn't rest on the model. The question travels as a multi
// round-trip result (SEP-2322): the first call returns the question and a signed
// request state, and the client calls again with the user's answer. For clients on
// older protocol versions the SDK turns this into an elicitation/create request, which
// needs a channel back to the client (stdio); over stateless HTTP they can't be asked.
// Clients that can't be asked must pass confirm: true instead.

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mattoddie/proxmox-mcp/internal/js"
)

// confirmTTL is how long a question stays valid: an answer arriving later asks again.
const confirmTTL = 10 * time.Minute

// confirmKey is the input request ID of the question, and the name of its one field.
const confirmKey = "confirm"

// inputRequiredVersion is the protocol revision from which the question travels in the
// tool result instead of as a request from the server. Versions are dates (YYYY-MM-DD),
// so they compare as strings.
const inputRequiredVersion = "2026-07-28"

const confirmArgDescription = "Only for clients that can't ask the user themselves: must be true. Set it only once the user has agreed to this exact change"

const confirmDescription = " Asks the user to confirm before destroying data (or needs confirm: true when the client can't ask)."

// confirmHelp is the server instructions' explanation of confirmations.
const confirmHelp = "Tools that destroy data (guests, disks, snapshots, backups) ask the user to confirm through the client; if the client can't ask, they need confirm=true, which you should only pass once the user has agreed to that exact change. "

const declinedNote = "The user did not confirm, so nothing was changed. Don't try again unless they ask."

// question is what a confirmed tool asks: the text shown to the user, and the record it
// describes. An answer only counts while both are unchanged, so the user can't approve
// one version of a guest and have another one destroyed. Record must leave out values that
// change by themselves (uptime, usage), or every yes would be asked again. A question with
// no text means these arguments destroy nothing, so the tool goes ahead without asking.
type question struct {
	Text   string
	Record any
}

// digest identifies the question and the record as they were when the user was asked.
func (q question) digest() []byte {
	h := sha256.New()
	h.Write([]byte(q.Text))
	h.Write([]byte{0})
	h.Write(sortedJSON(q.Record))
	return h.Sum(nil)
}

// sortedJSON is v as JSON with sorted keys: Proxmox returns an object's keys in a different
// order from one request to the next, and Obj keeps the order.
func sortedJSON(v any) []byte {
	var plain any
	if json.Unmarshal([]byte(js.Stringify(js.V(v), "")), &plain) != nil {
		return nil // no record
	}
	b, _ := json.Marshal(plain)
	return b
}

// nonceLen is the length of the random value that makes each request state single-use.
const nonceLen = 16

// confirmState signs request states, so a client can't skip the question by sending an
// answer it was never asked for, reuse one answer for a different call or a changed
// record, or send the same answer twice.
type confirmState struct {
	key  []byte
	mu   sync.Mutex
	used map[string]int64 // nonces of answers already acted on, with their expiry
}

func newConfirmState() *confirmState {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		panic(err)
	}
	return &confirmState{key: key, used: map[string]int64{}}
}

func (s *confirmState) mac(tool string, args, digest, nonce []byte, expiry int64) []byte {
	m := hmac.New(sha256.New, s.key)
	for _, part := range [][]byte{[]byte(tool), args, digest, nonce} {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(part)))
		m.Write(n[:])
		m.Write(part)
	}
	var e [8]byte
	binary.BigEndian.PutUint64(e[:], uint64(expiry))
	m.Write(e[:])
	return m.Sum(nil)
}

// sign returns a single-use request state for this call and question, valid for confirmTTL.
func (s *confirmState) sign(tool string, args, digest []byte, now time.Time) string {
	expiry := now.Add(confirmTTL).Unix()
	head := make([]byte, 8+nonceLen)
	binary.BigEndian.PutUint64(head, uint64(expiry))
	if _, err := rand.Read(head[8:]); err != nil {
		panic(err)
	}
	enc := base64.RawURLEncoding
	return enc.EncodeToString(head) + "." + enc.EncodeToString(s.mac(tool, args, digest, head[8:], expiry))
}

// redeem reports whether state was signed for this call and question, hasn't expired and
// hasn't been redeemed before, and marks it redeemed, so one answer acts only once.
func (s *confirmState) redeem(state, tool string, args, digest []byte, now time.Time) bool {
	h, sum, ok := strings.Cut(state, ".")
	if !ok {
		return false
	}
	enc := base64.RawURLEncoding
	head, err := enc.DecodeString(h)
	if err != nil || len(head) != 8+nonceLen {
		return false
	}
	got, err := enc.DecodeString(sum)
	if err != nil {
		return false
	}
	expiry, nonce := int64(binary.BigEndian.Uint64(head)), head[8:]
	if now.Unix() > expiry || !hmac.Equal(got, s.mac(tool, args, digest, nonce, expiry)) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for n, exp := range s.used {
		if now.Unix() > exp {
			delete(s.used, n) // expired states are refused anyway
		}
	}
	if _, seen := s.used[string(nonce)]; seen {
		return false
	}
	s.used[string(nonce)] = expiry
	return true
}

// canonicalArgs returns a call's arguments without dry_run and confirm, with sorted keys,
// so the same call signs the same way on every round.
func canonicalArgs(a *Obj) []byte {
	args := a.Clone()
	args.Delete("dry_run")
	args.Delete(confirmKey)
	return sortedJSON(args)
}

// elicitAvailable reports whether the server can ask the user a form question.
func elicitAvailable(caps *mcp.ClientCapabilities, version string, statelessHTTP bool) bool {
	if caps == nil || caps.Elicitation == nil {
		return false
	}
	// Elicitation with neither mode listed means form, for older clients.
	if caps.Elicitation.Form == nil && caps.Elicitation.URL != nil {
		return false
	}
	return version >= inputRequiredVersion || !statelessHTTP
}

func (c *Context) canElicit(req *mcp.CallToolRequest) bool {
	return elicitAvailable(req.ClientCapabilities(), req.ProtocolVersion(), c.StatelessHTTP)
}

// confirmProp is the confirm argument of the tools that ask.
var confirmProp = P(confirmKey, Bool().Opt().D(confirmArgDescription))

// confirmStep decides what a tool that asks does with this call: nil means run the handler,
// otherwise it's the result to return (the question, the refusal or the error). What happened
// goes in state, for the audit log.
func (c *Context) confirmStep(ctx context.Context, name string, d Def, req *mcp.CallToolRequest, a *Obj, state *guarded) *mcp.CallToolResult {
	canAsk := c.canElicit(req)
	answer, answered := req.Params.InputResponses[confirmKey].(*mcp.ElicitResult)
	if canAsk && answered && (answer.Action != "accept" || answer.Content[confirmKey] != true) {
		// Nothing changes on a no, so it needs no checks.
		action := answer.Action
		if action == "accept" {
			action = "decline"
		}
		state.confirmation = "declined"
		return ok(js.O("done", false, "user_answer", action, "note", declinedNote))
	}
	// Confirm builds the question from the state as it is now, on the answer too: a yes only
	// counts for the question the user saw, about the record as it was then.
	q, err := d.Confirm(ctx, a)
	if err != nil {
		return fail(err)
	}
	if q.Text == "" {
		return nil
	}
	if !canAsk {
		if a.Get(confirmKey) == true {
			state.confirmation = "argument"
			return nil
		}
		return fail(fmt.Errorf("%s needs the user's confirmation, and this client can't ask them. Ask the user yourself, and call again with confirm: true only once they agree: %s", lowerFirst(d.Title), q.Text))
	}
	args, digest, now := canonicalArgs(a), q.digest(), time.Now()
	if answered && c.confirm.redeem(req.Params.RequestState, name, args, digest, now) {
		state.confirmation = "user"
		return nil
	}
	// No answer yet, or a yes that doesn't count (the record changed, it expired, or it was
	// already used): ask, again if need be.
	state.confirmation = "asked"
	return &mcp.CallToolResult{
		InputRequests: mcp.InputRequestMap{confirmKey: &mcp.ElicitParams{
			Message: q.Text,
			RequestedSchema: &jsonschema.Schema{
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					confirmKey: {Type: "boolean", Title: "Confirm", Description: "Tick to go ahead", Default: json.RawMessage("false")},
				},
				Required: []string{confirmKey},
			},
		}},
		RequestState: c.confirm.sign(name, args, digest, now),
	}
}

// lowerFirst lower-cases the first letter of s, for a title used mid-sentence.
func lowerFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError {
		return s
	}
	return string(unicode.ToLower(r)) + s[n:]
}
