package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mattoddie/emby-mcp/internal/config"
)

// confirmFixture is an MCP session with one confirmed test tool, "test_change".
type confirmFixture struct {
	session *mcp.ClientSession
	confirm *confirmState
	context *Context
	mu      sync.Mutex
	ran     int      // times the tool's handler ran
	asked   []string // elicitation messages the client was shown
	version int      // the record the question describes; a test can change it between rounds
	gone    bool     // the record no longer exists
	onAsk   func()   // runs after each question, while the user "thinks"
}

type confirmTestArgs struct {
	ID       int    `json:"id" jsonschema:"Record ID"`
	Note     string `json:"note,omitempty" jsonschema:"Not in the question"`
	Harmless bool   `json:"harmless,omitempty" jsonschema:"Nothing to confirm"`
}

// newConfirmFixture connects a client that answers every question with answer (nil: the
// client has no elicitation support).
func newConfirmFixture(t *testing.T, answer *mcp.ElicitResult, auditLog ...string) *confirmFixture {
	t.Helper()
	return newConfirmFixtureVersion(t, "", answer, auditLog...)
}

// newConfirmFixtureVersion is newConfirmFixture with a client on the given protocol
// version ("": the latest).
func newConfirmFixtureVersion(t *testing.T, version string, answer *mcp.ElicitResult, auditLog ...string) *confirmFixture {
	t.Helper()
	f := &confirmFixture{}
	s := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	opts := config.Tools{AllowWrites: true, Toolsets: map[string]bool{"test": true}}
	c := &Context{Server: s, Tools: opts, audited: map[string]func(json.RawMessage) bool{}, tools: map[string]bool{}, confirm: newConfirmState()}
	if len(auditLog) > 0 {
		s.AddReceivingMiddleware(newAuditLog(auditLog[0]).middleware(c.audited))
	}
	addConfirmed(c, Def{Toolset: "test", Name: "test_change", Title: "Change record", Gate: Write},
		func(_ context.Context, in *confirmTestArgs) (question, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.gone {
				return question{}, errors.New("no such record")
			}
			if in.Harmless {
				return question{}, nil
			}
			return question{"Change record " + jsonString(in.ID) + "?", Obj{"id": in.ID, "version": f.version}}, nil
		},
		func(_ context.Context, in confirmTestArgs) (any, error) {
			f.mu.Lock()
			f.ran++
			f.mu.Unlock()
			return Obj{"changed": in.ID}, nil
		})
	st, ct := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := s.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	var copts *mcp.ClientOptions
	if answer != nil {
		copts = &mcp.ClientOptions{ElicitationHandler: func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			f.mu.Lock()
			f.asked = append(f.asked, req.Params.Message)
			onAsk := f.onAsk
			f.mu.Unlock()
			if onAsk != nil {
				onAsk()
			}
			return answer, nil
		}}
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, copts).Connect(ctx, ct, &mcp.ClientSessionOptions{ProtocolVersion: version})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	f.session, f.confirm, f.context = session, c.confirm, c
	return f
}

func jsonString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func (f *confirmFixture) call(t *testing.T, args map[string]any) (*mcp.CallToolResult, Obj) {
	t.Helper()
	res, err := f.session.CallTool(context.Background(), &mcp.CallToolParams{Name: "test_change", Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	var out Obj
	if len(res.Content) > 0 {
		if tc, ok := res.Content[0].(*mcp.TextContent); ok {
			_ = json.Unmarshal([]byte(tc.Text), &out)
		}
	}
	return res, out
}

func (f *confirmFixture) text(res *mcp.CallToolResult) string {
	if len(res.Content) == 0 {
		return ""
	}
	tc, _ := res.Content[0].(*mcp.TextContent)
	if tc == nil {
		return ""
	}
	return tc.Text
}

func accept(confirm bool) *mcp.ElicitResult {
	return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": confirm}}
}

func TestConfirmAccept(t *testing.T) {
	f := newConfirmFixture(t, accept(true))
	res, out := f.call(t, map[string]any{"id": 7})
	if res.IsError {
		t.Fatalf("error: %s", f.text(res))
	}
	if f.ran != 1 {
		t.Fatalf("handler ran %d times, want 1", f.ran)
	}
	if len(f.asked) != 1 || f.asked[0] != "Change record 7?" {
		t.Fatalf("asked %q", f.asked)
	}
	if out["changed"] != float64(7) {
		t.Fatalf("result %v", out)
	}
}

func TestConfirmDecline(t *testing.T) {
	for _, action := range []string{"decline", "cancel"} {
		t.Run(action, func(t *testing.T) {
			f := newConfirmFixture(t, &mcp.ElicitResult{Action: action})
			res, out := f.call(t, map[string]any{"id": 7})
			if res.IsError {
				t.Fatalf("error: %s", f.text(res))
			}
			if f.ran != 0 {
				t.Fatal("handler ran after the user said no")
			}
			if out["user_answer"] != action || out["done"] != false {
				t.Fatalf("result %v", out)
			}
		})
	}
}

func TestConfirmAcceptUnticked(t *testing.T) {
	f := newConfirmFixture(t, accept(false))
	_, out := f.call(t, map[string]any{"id": 7})
	if f.ran != 0 {
		t.Fatal("handler ran without the box ticked")
	}
	if out["user_answer"] != "decline" {
		t.Fatalf("result %v", out)
	}
}

func TestConfirmDryRunSkipsQuestion(t *testing.T) {
	f := newConfirmFixture(t, accept(true))
	res, _ := f.call(t, map[string]any{"id": 7, "dry_run": true})
	if res.IsError {
		t.Fatalf("error: %s", f.text(res))
	}
	if len(f.asked) != 0 {
		t.Fatalf("asked %q in a dry run", f.asked)
	}
}

func TestConfirmNoElicitationNeedsArg(t *testing.T) {
	f := newConfirmFixture(t, nil)
	res, _ := f.call(t, map[string]any{"id": 7})
	if !res.IsError || !strings.Contains(f.text(res), "confirm: true only once they agree: Change record 7?") {
		t.Fatalf("want an error with the question, asking for confirm: true, got %q", f.text(res))
	}
	if f.ran != 0 {
		t.Fatal("handler ran without confirmation")
	}
	res, _ = f.call(t, map[string]any{"id": 7, "confirm": true})
	if res.IsError || f.ran != 1 {
		t.Fatalf("with confirm: true: ran %d, %q", f.ran, f.text(res))
	}
}

func TestConfirmArgDoesNotSkipQuestion(t *testing.T) {
	f := newConfirmFixture(t, &mcp.ElicitResult{Action: "decline"})
	f.call(t, map[string]any{"id": 7, "confirm": true})
	if len(f.asked) != 1 || f.ran != 0 {
		t.Fatalf("asked %d times, ran %d: confirm: true must not skip the question", len(f.asked), f.ran)
	}
}

func TestConfirmOnlyAsksWhenNeeded(t *testing.T) {
	for _, answer := range []*mcp.ElicitResult{accept(true), nil} {
		f := newConfirmFixture(t, answer)
		res, _ := f.call(t, map[string]any{"id": 7, "harmless": true})
		if res.IsError || len(f.asked) != 0 || f.ran != 1 {
			t.Fatalf("asked %q, ran %d: %s", f.asked, f.ran, f.text(res))
		}
	}
}

func TestConfirmStatelessLegacyCannotAsk(t *testing.T) {
	form := &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{}}
	urlOnly := &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{URL: &mcp.URLElicitationCapabilities{}}}
	for _, tc := range []struct {
		name      string
		caps      *mcp.ClientCapabilities
		version   string
		stateless bool
		want      bool
	}{
		{"stdio legacy", form, "2025-11-25", false, true},
		{"http legacy", form, "2025-11-25", true, false},
		{"http current", form, "2026-07-28", true, true},
		{"no capability", &mcp.ClientCapabilities{}, "2026-07-28", false, false},
		{"nil capabilities", nil, "2026-07-28", false, false},
		{"url only", urlOnly, "2026-07-28", false, false},
		{"unknown version over http", form, "", true, false},
	} {
		if got := elicitAvailable(tc.caps, tc.version, tc.stateless); got != tc.want {
			t.Errorf("%s: elicitAvailable = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestConfirmStateBoundToCallAndQuestion(t *testing.T) {
	s := newConfirmState()
	now := time.Now()
	args, q := []byte(`{"collection":1}`), question{"Delete collection 1?", Obj{"id": 1, "name": "A"}}.digest()
	for _, tc := range []struct {
		name         string
		tool         string
		args, digest []byte
		want         bool
	}{
		{"matching call", "emby_delete_collection", args, q, true},
		{"other arguments", "emby_delete_collection", []byte(`{"collection":2}`), q, false},
		{"another tool", "emby_delete_playlist", args, q, false},
		{"changed record", "emby_delete_collection", args, question{"Delete collection 1?", Obj{"id": 1, "name": "B"}}.digest(), false},
		{"other question", "emby_delete_collection", args, question{"Delete collection 1 now?", Obj{"id": 1, "name": "A"}}.digest(), false},
	} {
		state := s.sign("emby_delete_collection", args, q, now)
		if got := s.redeem(state, tc.tool, tc.args, tc.digest, now); got != tc.want {
			t.Errorf("%s: redeem = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestConfirmStateSingleUse(t *testing.T) {
	s := newConfirmState()
	now := time.Now()
	state := s.sign("t", nil, nil, now)
	if !s.redeem(state, "t", nil, nil, now) {
		t.Fatal("first use refused")
	}
	if s.redeem(state, "t", nil, nil, now) {
		t.Fatal("the same answer was accepted twice")
	}
	if !s.redeem(s.sign("t", nil, nil, now), "t", nil, nil, now) {
		t.Fatal("a new question for the same call was refused")
	}
}

func TestConfirmStateForgetsExpired(t *testing.T) {
	s := newConfirmState()
	now := time.Now()
	s.redeem(s.sign("t", nil, nil, now), "t", nil, nil, now)
	later := now.Add(11 * time.Minute)
	s.redeem(s.sign("t", nil, nil, later), "t", nil, nil, later)
	if len(s.used) != 1 {
		t.Fatalf("%d used states kept, want only the unexpired one", len(s.used))
	}
}

func TestConfirmForgedState(t *testing.T) {
	s := newConfirmState()
	now := time.Now()
	args := []byte(`{"collection":1}`)
	state := s.sign("t", args, nil, now)
	_, sum, _ := strings.Cut(state, ".")
	for _, forged := range []string{"", "x", state + "A", strings.Replace(state, ".", ".A", 1), "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA." + sum, newConfirmState().sign("t", args, nil, now)} {
		if s.redeem(forged, "t", args, nil, now) {
			t.Errorf("forged state %q accepted", forged)
		}
	}
}

func TestConfirmExpiredState(t *testing.T) {
	s := newConfirmState()
	now := time.Now()
	if !s.redeem(s.sign("t", nil, nil, now), "t", nil, nil, now.Add(9*time.Minute)) {
		t.Fatal("refused within 10 minutes")
	}
	if s.redeem(s.sign("t", nil, nil, now), "t", nil, nil, now.Add(11*time.Minute)) {
		t.Fatal("accepted after 10 minutes")
	}
}

func TestConfirmAsksAgainWhenRecordChanges(t *testing.T) {
	f := newConfirmFixture(t, accept(true))
	changed := false
	f.onAsk = func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if !changed { // someone edits the record while the user reads the first question
			changed = true
			f.version++
		}
	}
	res, _ := f.call(t, map[string]any{"id": 7})
	if res.IsError {
		t.Fatalf("error: %s", f.text(res))
	}
	if len(f.asked) != 2 || f.ran != 1 {
		t.Fatalf("asked %d times, ran %d: want a second question about the changed record, then one change", len(f.asked), f.ran)
	}
}

func TestLowerFirst(t *testing.T) {
	for in, want := range map[string]string{"Delete a playlist": "delete a playlist", "": "", "Émettre": "émettre", "emby_x": "emby_x"} {
		if got := lowerFirst(in); got != want {
			t.Errorf("lowerFirst(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCanonicalArgsIgnoresConfirmAndDryRun(t *testing.T) {
	a := canonicalArgs(json.RawMessage(`{"b":1,"a":2,"confirm":true}`))
	b := canonicalArgs(json.RawMessage(`{"a":2,"dry_run":false,"b":1}`))
	if string(a) != string(b) {
		t.Fatalf("%s != %s", a, b)
	}
}

func TestConfirmAuditsQuestion(t *testing.T) {
	for version, want := range map[string][]string{
		"":           {`"outcome":"asked_user"`, `"outcome":"declined"`},
		"2025-11-25": {`"outcome":"declined"`}, // asked and answered inside the one call
	} {
		path := filepath.Join(t.TempDir(), "audit.log")
		f := newConfirmFixtureVersion(t, version, &mcp.ElicitResult{Action: "decline"}, path)
		f.call(t, map[string]any{"id": 7})
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(b)), "\n")
		if len(lines) != len(want) {
			t.Fatalf("version %q audit log:\n%s", version, b)
		}
		for i, w := range want {
			if !strings.Contains(lines[i], w) {
				t.Fatalf("version %q audit log:\n%s", version, b)
			}
		}
	}
}

func TestConfirmAuditsWhoConfirmed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer *mcp.ElicitResult // nil: the client can't ask
		args   map[string]any
		want   string
	}{
		{"user", accept(true), map[string]any{"id": 7}, `"confirmed_by":"user"`},
		{"argument", nil, map[string]any{"id": 7, "confirm": true}, `"confirmed_by":"argument"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "audit.log")
			f := newConfirmFixture(t, tc.answer, path)
			f.call(t, tc.args)
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(b)), "\n")
			last := lines[len(lines)-1]
			if !strings.Contains(last, `"outcome":"ok"`) || !strings.Contains(last, tc.want) {
				t.Fatalf("audit log:\n%s", b)
			}
		})
	}
}

// Clients on protocol versions before 2026-07-28 get an elicitation/create request instead
// of a multi round-trip result.
func TestConfirmLegacyProtocol(t *testing.T) {
	for _, version := range []string{"2025-11-25", "2025-06-18"} {
		for _, tc := range []struct {
			answer *mcp.ElicitResult
			ran    int
		}{{accept(true), 1}, {&mcp.ElicitResult{Action: "decline"}, 0}} {
			t.Run(version+" "+tc.answer.Action, func(t *testing.T) {
				f := newConfirmFixtureVersion(t, version, tc.answer)
				if got := f.session.InitializeResult().ProtocolVersion; got != version {
					t.Fatalf("negotiated %s, want %s", got, version)
				}
				res, _ := f.call(t, map[string]any{"id": 7})
				if res.IsError || len(f.asked) != 1 || f.ran != tc.ran {
					t.Fatalf("asked %d times, ran %d (want %d): %s", len(f.asked), f.ran, tc.ran, f.text(res))
				}
			})
		}
	}
}

// An accept sent without having been asked must lead to the question, not the change.
func TestConfirmUnaskedAnswerIsAsked(t *testing.T) {
	f := newConfirmFixture(t, &mcp.ElicitResult{Action: "decline"})
	for _, state := range []string{"", "forged.state"} {
		f.asked = nil
		_, err := f.session.CallTool(context.Background(), &mcp.CallToolParams{Name: "test_change", Arguments: map[string]any{"id": 7},
			InputResponses: mcp.InputResponseMap{confirmKey: accept(true)}, RequestState: state})
		if err != nil {
			t.Fatal(err)
		}
		if len(f.asked) != 1 || f.ran != 0 {
			t.Fatalf("state %q: asked %d times, ran %d", state, len(f.asked), f.ran)
		}
	}
}

// A yes covers the arguments and the tool it was given for, even what the question doesn't mention.
func TestConfirmAnswerBoundToCall(t *testing.T) {
	agreed := canonicalArgs(json.RawMessage(`{"id":7,"note":"agreed"}`))
	digest := question{"Change record 7?", Obj{"id": 7, "version": 0}}.digest()
	for _, tc := range []struct {
		name, tool, note string
		ran              int
	}{
		{"same call", "test_change", "agreed", 1},
		{"other arguments", "test_change", "changed", 0},
		{"another tool's answer", "test_other", "agreed", 0},
	} {
		f := newConfirmFixture(t, &mcp.ElicitResult{Action: "decline"})
		_, err := f.session.CallTool(context.Background(), &mcp.CallToolParams{Name: "test_change", Arguments: map[string]any{"id": 7, "note": tc.note},
			InputResponses: mcp.InputResponseMap{confirmKey: accept(true)}, RequestState: f.confirm.sign(tc.tool, agreed, digest, time.Now())})
		if err != nil {
			t.Fatal(err)
		}
		if f.ran != tc.ran || len(f.asked) != 1-tc.ran {
			t.Errorf("%s: ran %d, asked %d times", tc.name, f.ran, len(f.asked))
		}
	}
}

// An older client over stateless HTTP isn't asked, even if it says it can be.
func TestConfirmUsesStatelessSetting(t *testing.T) {
	f := newConfirmFixtureVersion(t, "2025-11-25", accept(true))
	f.context.StatelessHTTP = true
	res, _ := f.call(t, map[string]any{"id": 7})
	if !res.IsError || len(f.asked) != 0 || f.ran != 0 {
		t.Fatalf("asked %q, ran %d: %s", f.asked, f.ran, f.text(res))
	}
}

// One answer sent many times at once acts once.
func TestConfirmStateSingleUseConcurrently(t *testing.T) {
	s := newConfirmState()
	now := time.Now()
	for i := range 1000 { // other answers, so that the calls overlap
		s.used[strconv.Itoa(i)] = now.Add(time.Hour).Unix()
	}
	for range 50 {
		state := s.sign("t", nil, nil, now)
		var redeemed atomic.Int32
		start := make(chan struct{})
		var wg sync.WaitGroup
		for range 100 {
			wg.Go(func() {
				<-start
				if s.redeem(state, "t", nil, nil, now) {
					redeemed.Add(1)
				}
			})
		}
		close(start)
		wg.Wait()
		if n := redeemed.Load(); n != 1 {
			t.Fatalf("redeemed %d times", n)
		}
	}
}

func TestQuotedCutsLongNames(t *testing.T) {
	if got, want := quoted(strings.Repeat("é", 101)), `"`+strings.Repeat("é", 100)+`…"`; got != want {
		t.Errorf("quoted = %s", got)
	}
}

// On older protocol versions both rounds are one call: an error after the question is an error.
func TestConfirmAuditsErrorAfterQuestion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	f := newConfirmFixtureVersion(t, "2025-11-25", accept(true), path)
	f.onAsk = func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.gone = true
	}
	if res, _ := f.call(t, map[string]any{"id": 7}); !res.IsError {
		t.Fatal("want an error")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"outcome":"error"`) {
		t.Fatalf("audit log:\n%s", b)
	}
}
