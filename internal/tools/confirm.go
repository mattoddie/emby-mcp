package tools

// Confirmations: calls that lose something for good (deleting a collection or playlist, a
// "replace all" metadata refresh) ask the user directly through the MCP client (form elicitation) before going
// ahead, so the check doesn't rest on the model. The question travels as a multi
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
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mattoddie/emby-mcp/internal/emby"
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

const confirmDescription = " Asks the user to confirm first (or needs confirm: true when the client can't ask)."

const declinedNote = "The user did not confirm, so nothing was changed. Don't try again unless they ask."

// question is what a confirmed tool asks: the text shown to the user, and the record it
// describes. An answer only counts while both are unchanged, so the user can't approve
// deleting one collection and have it filled with something else first. Record must leave out
// values that change by themselves, or every yes would be asked again. A question with no
// text means there is nothing to confirm, so the tool goes ahead without asking.
type question struct {
	Text   string
	Record any
}

// digest identifies the question and the record as they were when the user was asked.
func (q question) digest() []byte {
	h := sha256.New()
	h.Write([]byte(q.Text))
	h.Write([]byte{0})
	b, _ := json.Marshal(q.Record) // map keys are sorted, so the same record hashes the same
	h.Write(b)
	return h.Sum(nil)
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
func canonicalArgs(raw json.RawMessage) []byte {
	args := map[string]any{}
	_ = json.Unmarshal(raw, &args) // the SDK has already checked it
	delete(args, "dry_run")
	delete(args, confirmKey)
	b, _ := json.Marshal(args)
	return b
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

func addConfirmArg(s *jsonschema.Schema) {
	if s.Properties == nil {
		s.Properties = map[string]*jsonschema.Schema{}
	}
	s.Properties[confirmKey] = &jsonschema.Schema{Type: "boolean", Description: confirmArgDescription}
}

// confirmationKey is the context key of a *string that the audit log reads: what happened to
// the call's question ("asked", "declined", "user" or "argument").
type confirmationKey struct{}

func setConfirmation(ctx context.Context, what string) {
	if p, ok := ctx.Value(confirmationKey{}).(*string); ok {
		*p = what
	}
}

// confirmStep decides what a tool that asks does with this call: nil means run the handler,
// otherwise it's the result to return (the question, the refusal or the error).
func (c *Context) confirmStep(ctx context.Context, d Def, req *mcp.CallToolRequest, ask func(context.Context) (question, error)) *mcp.CallToolResult {
	canAsk := c.canElicit(req)
	answer, answered := req.Params.InputResponses[confirmKey].(*mcp.ElicitResult)
	if canAsk && answered && (answer.Action != "accept" || answer.Content[confirmKey] != true) {
		// Nothing changes on a no, so it needs no checks.
		action := answer.Action
		if action == "accept" {
			action = "decline"
		}
		setConfirmation(ctx, "declined")
		return textResult(Obj{"done": false, "user_answer": action, "note": declinedNote})
	}
	if !canAsk {
		var args struct {
			Confirm bool `json:"confirm"`
		}
		confirmed := json.Unmarshal(req.Params.Arguments, &args) == nil && args.Confirm
		q, err := ask(ctx)
		switch {
		case err == nil && q.Text == "":
			return nil
		case confirmed:
			// The handler makes its own checks, so a read only the question needs can't
			// stop a call the user has agreed to.
			setConfirmation(ctx, "argument")
			return nil
		case err != nil:
			return errorResult(err)
		}
		return errorResult(fmt.Errorf("%s needs the user's confirmation, and this client can't ask them. Ask the user yourself, and call again with confirm: true only once they agree: %s", lowerFirst(d.Title), q.Text))
	}
	// Ask builds the question from the state as it is now, on the answer too: a yes only
	// counts for the question the user saw, about the record as it was then.
	q, err := ask(ctx)
	if err != nil {
		return errorResult(err)
	}
	if q.Text == "" {
		return nil
	}
	args, digest, now := canonicalArgs(req.Params.Arguments), q.digest(), time.Now()
	if answered && c.confirm.redeem(req.Params.RequestState, d.Name, args, digest, now) {
		setConfirmation(ctx, "user")
		return nil
	}
	// No answer yet, or a yes that doesn't count (the record changed, it expired, or it was
	// already used): ask, again if need be.
	setConfirmation(ctx, "asked")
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
		RequestState: c.confirm.sign(d.Name, args, digest, now),
	}
}

func errorResult(err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "Error: " + err.Error()}}, IsError: true}
}

// lowerFirst lower-cases the first letter of s, for a title used mid-sentence.
func lowerFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError {
		return s
	}
	return string(unicode.ToLower(r)) + s[n:]
}

// maxQuotedLen is how many characters of a name a question shows, and maxListed how many
// single items of a list it names.
const (
	maxQuotedLen = 100
	maxListed    = 10
)

// quoted is a name in quotes, with line breaks escaped and cut short: the model can set
// names, so one must not pass for the question's own words or push the rest out of sight.
func quoted(name string) string {
	if r := []rune(name); len(r) > maxQuotedLen {
		name = string(r[:maxQuotedLen]) + "…"
	}
	return fmt.Sprintf("%q", name)
}

// deleteQuestion asks to delete a collection or playlist holding these items.
func deleteQuestion(item Obj, holds []Obj) (question, error) {
	what, err := containerKind(item)
	if err != nil {
		return question{}, err
	}
	id, name := emby.Str(item, "Id"), emby.Str(item, "Name")
	return question{
		fmt.Sprintf("Permanently delete the %s %s (id %s, %s)? Its description, artwork and tags are lost; the items themselves stay in the library. This can't be undone.", what, quoted(name), id, plural(len(holds), "item")),
		Obj{"id": id, "name": name, "items": contentIDs(what, holds)},
	}, nil
}

// contentIDs are the IDs of what a collection or playlist holds, for a question's record. A
// playlist's order is part of it; a collection comes sorted by dates that can change by
// themselves, so its order isn't.
func contentIDs(what string, holds []Obj) []string {
	ids := make([]string, len(holds))
	for i, it := range holds {
		ids[i] = emby.Str(it, "Id")
	}
	if what == "collection" {
		slices.Sort(ids)
	}
	return ids
}

// singleTypes are the item types with nothing inside them.
var singleTypes = map[string]bool{"Movie": true, "Episode": true, "Audio": true, "Video": true, "MusicVideo": true, "Trailer": true, "Photo": true, "Book": true, "AudioBook": true}

// refreshQuestion asks to replace all metadata of items. found has the items by ID, and holds
// what the collections and playlists among them contain. Anything that can have more inside it
// (a series, a collection, a library) comes first and is always named with its type and size,
// as is an ID that wasn't found; only a long list of single items is cut short.
func refreshQuestion(ids []string, found map[string]Obj, holds map[string][]Obj, images bool) question {
	var big, single []string
	record := make([]Obj, len(ids))
	for i, id := range ids {
		it, ok := found[id]
		typ, name := emby.Str(it, "Type"), quoted(emby.Str(it, "Name"))
		record[i] = Obj{"id": id, "type": typ, "name": emby.Str(it, "Name")}
		switch {
		case !ok:
			big = append(big, "id "+id+" (not found)")
			continue
		case singleTypes[typ]:
			single = append(single, name)
			continue
		}
		size := ""
		what := map[string]string{"BoxSet": "collection", "Playlist": "playlist", "CollectionFolder": "library"}[typ]
		if what != "" && typ != "CollectionFolder" {
			record[i]["items"] = contentIDs(what, holds[id])
			size = ", " + plural(len(holds[id]), "item")
		} else if n, ok := emby.Num(it, "RecursiveItemCount"); ok {
			size = ", " + plural(int(n), "item")
		} else if n, ok := emby.Num(it, "ChildCount"); ok {
			size = ", " + plural(int(n), "item")
		}
		big = append(big, fmt.Sprintf("%s (%s%s)", name, or(what, lowerFirst(typ)), size))
	}
	more := ""
	if n := len(single) - maxListed; n > 0 {
		single, more = single[:maxListed], fmt.Sprintf(" and %d more", n)
	}
	what, inside := "metadata", ""
	if images {
		what = "metadata and images"
	}
	if len(big) > 0 {
		inside = ", and everything inside them"
	}
	return question{
		fmt.Sprintf("Download all %s again for %s: %s%s%s? This overwrites every field that isn't locked: tags, edited titles and other changes made in Emby can be lost. This can't be undone.",
			what, plural(len(ids), "item"), strings.Join(append(big, single...), ", "), more, inside),
		record,
	}
}
