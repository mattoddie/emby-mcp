// Package tools defines emby-mcp's MCP tools and prompts.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mattoddie/emby-mcp/internal/config"
	"github.com/mattoddie/emby-mcp/internal/emby"
)

// Obj is a JSON object from the API.
type Obj = emby.Obj

// Gate is the setting a tool needs before it is registered.
type Gate int

const (
	Read   Gate = iota // always registered
	Write              // EMBY_ALLOW_WRITES
	Delete             // EMBY_ALLOW_DELETES (and EMBY_ALLOW_WRITES): deletes collections or playlists
)

func (g Gate) String() string {
	return [...]string{"read", "write", "delete"}[g]
}

// Context is shared by the tool definitions.
type Context struct {
	Server *mcp.Server
	Client *emby.Client
	config.Tools
	// Registered records each registered tool's toolset and gate, for the docs generator.
	Registered map[string]Info
	// audited maps each tool whose calls can change things to a test of
	// whether a call does, for the audit log.
	audited map[string]func(json.RawMessage) bool
	// tools records the registered tools, so prompts are only offered when
	// the tools they use are.
	tools map[string]bool
	// confirm signs the questions of tools that ask the user first (see confirm.go).
	confirm *confirmState
}

// Info describes a registered tool.
type Info struct {
	Toolset string
	Gate    Gate
}

// Def describes a tool.
type Def struct {
	Toolset     string
	Name        string
	Title       string
	Description string
	Gate        Gate
	// ReadOnly overrides the readOnlyHint annotation (defaults to Gate == Read).
	ReadOnly *bool
	// Destructive sets the destructiveHint annotation for tools that aren't read-only (default false).
	Destructive bool
	Idempotent  bool
	// OpenWorld marks tools that reach outside the Emby server.
	OpenWorld bool
	// Enums restricts string arguments to fixed values, keyed by argument name.
	Enums map[string][]string
	// Ranges sets the minimum and maximum of number arguments, keyed by argument name.
	Ranges map[string][2]float64
	// Keys restricts the keys of object (map) arguments, keyed by argument name.
	Keys map[string][]string
	// Changes, for a Read tool that can still change things (the raw tool),
	// says whether a call with these arguments does, so the audit log records
	// it. Calls of Write and Delete tools are always recorded.
	Changes func(args json.RawMessage) bool
}

func boolPtr(b bool) *bool        { return &b }
func floatPtr(f float64) *float64 { return &f }

// schemaFor infers the input schema from In: descriptions come from
// `jsonschema` tags, optional fields have `omitempty`, and Enums and Ranges
// become enum lists and minimum/maximum.
func schemaFor[In any](d Def) *jsonschema.Schema {
	s, err := jsonschema.For[In](nil)
	if err != nil {
		panic(fmt.Sprintf("tool %s: %v", d.Name, err))
	}
	var walk func(*jsonschema.Schema)
	walk = func(s *jsonschema.Schema) {
		if s == nil {
			return
		}
		// Optional pointer and slice fields infer as ["null", T]; plain T reads better, and omitting the argument is how to leave it out.
		if len(s.Types) == 2 && contains(s.Types, "null") {
			for _, t := range s.Types {
				if t != "null" {
					s.Type, s.Types = t, nil
				}
			}
		}
		for name, p := range s.Properties {
			if values, ok := d.Enums[name]; ok {
				target := p
				if (p.Type == "array" || contains(p.Types, "array")) && p.Items != nil {
					target = p.Items // a list of fixed values
				}
				target.Enum = nil
				for _, v := range values {
					target.Enum = append(target.Enum, v)
				}
			}
			if r, ok := d.Ranges[name]; ok {
				p.Minimum, p.Maximum = floatPtr(r[0]), floatPtr(r[1])
			}
			if keys, ok := d.Keys[name]; ok {
				names := &jsonschema.Schema{Type: "string"}
				for _, k := range keys {
					names.Enum = append(names.Enum, k)
				}
				p.PropertyNames = names
			}
			walk(p)
			walk(p.Items)
			walk(p.AdditionalProperties)
		}
	}
	walk(s)
	return s
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// textResult renders a handler's value as indented JSON.
func textResult(v any) *mcp.CallToolResult {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		b = []byte(fmt.Sprintf("%v", v))
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}
}

// add registers a tool if its toolset and gate are enabled.
func add[In any](c *Context, d Def, h func(ctx context.Context, in In) (any, error)) {
	register(c, d, nil, h)
}

// addConfirmed registers a tool that asks the user before it loses something for good: ask
// returns the question, with the record it describes (fetched fresh each time; a yes only
// counts while it's unchanged), or no text when these arguments lose nothing. Ask should
// refuse calls the handler would refuse, so the user isn't asked about a change that can't
// happen. It can change in: a name it resolved becomes the ID, so the handler acts on what the
// user saw. Clients that can't ask the user must pass confirm: true instead. Dry runs never ask.
func addConfirmed[In any](c *Context, d Def, ask func(ctx context.Context, in *In) (question, error), h func(ctx context.Context, in In) (any, error)) {
	register(c, d, ask, h)
}

func register[In any](c *Context, d Def, ask func(ctx context.Context, in *In) (question, error), h func(ctx context.Context, in In) (any, error)) {
	if !c.Toolsets[d.Toolset] {
		return
	}
	if c.DenyTools[d.Name] {
		return
	}
	if d.Gate == Write && !c.AllowWrites {
		return
	}
	if d.Gate == Delete && !(c.AllowWrites && c.AllowDeletes) {
		return
	}
	readOnly := d.Gate == Read
	if d.ReadOnly != nil {
		readOnly = *d.ReadOnly
	}
	ann := &mcp.ToolAnnotations{Title: d.Title, ReadOnlyHint: readOnly, IdempotentHint: d.Idempotent, OpenWorldHint: boolPtr(d.OpenWorld)}
	if !readOnly {
		ann.DestructiveHint = boolPtr(d.Destructive)
	}
	schema := schemaFor[In](d)
	// Tools that can change things preview the change with dry_run.
	canDryRun := d.Gate != Read || (d.Changes != nil && c.AllowWrites)
	if canDryRun {
		if schema.Properties == nil {
			schema.Properties = map[string]*jsonschema.Schema{}
		}
		schema.Properties["dry_run"] = &jsonschema.Schema{Type: "boolean", Description: dryRunDescription}
	}
	if ask != nil {
		addConfirmArg(schema)
	}
	tool := &mcp.Tool{Name: d.Name, Title: d.Title, Description: d.Description, Annotations: ann, InputSchema: schema}
	mcp.AddTool(c.Server, tool, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		var dry *emby.DryRun
		if canDryRun && dryRunRequested(req) {
			ctx, dry = emby.WithDryRun(ctx)
		}
		if ask != nil && dry == nil {
			if res := c.confirmStep(ctx, d, req, func(ctx context.Context) (question, error) { return ask(ctx, &in) }); res != nil {
				return res, nil, nil
			}
		}
		out, err := h(ctx, in)
		if dry != nil && err == nil {
			res := any(dryRunResult(dry.Requests(), out))
			if d.Toolset == "raw" { // the body can hold passwords, as its results can
				res = redactSecrets(normJSON(res))
			}
			return textResult(res), nil, nil
		}
		if err != nil {
			// A handler that fails part way returns what it did as well, so the
			// model knows what changed.
			res := errorResult(err)
			if out != nil {
				res.Content = append(res.Content, textResult(out).Content...)
			}
			return res, nil, nil
		}
		return textResult(out), nil, nil
	})
	c.tools[d.Name] = true
	if c.Registered != nil {
		c.Registered[d.Name] = Info{Toolset: d.Toolset, Gate: d.Gate}
	}
	switch {
	case d.Gate != Read:
		c.audited[d.Name] = func(json.RawMessage) bool { return true }
	case d.Changes != nil:
		c.audited[d.Name] = d.Changes
	}
}

const dryRunDescription = "Preview only: check the call and return the first request it would send to Emby, with the current state and the fields that would change, without sending anything. Nothing is changed"

const dryRunNote = "Nothing was changed: this was a dry run. would_send is the first request that would change something, and it was not sent. Call again without dry_run to make the change."

// dryRunRequested reports whether a call passed dry_run: true.
func dryRunRequested(req *mcp.CallToolRequest) bool {
	if req == nil || req.Params == nil || len(req.Params.Arguments) == 0 {
		return false
	}
	var a struct {
		DryRun bool `json:"dry_run"`
	}
	return json.Unmarshal(req.Params.Arguments, &a) == nil && a.DryRun
}

// dryRunResult describes what a dry run stopped, in the shape the other
// mattoddie MCP servers use: {dry_run, would_send: {method, path, query,
// body}, current, changes} for the first request that would change
// something. A tool that would have sent nothing returns what it would have
// returned instead.
func dryRunResult(reqs []emby.PlannedRequest, out any) Obj {
	if len(reqs) == 0 {
		return Obj{"dry_run": true, "would_send": nil, "result": out,
			"note": "Nothing was changed: this was a dry run, and the call wouldn't send any change to Emby. result is what it returned."}
	}
	r := reqs[0]
	send := Obj{"method": r.Method, "path": r.Path}
	if r.Query != "" {
		send["query"] = r.Query
	}
	body := normJSON(r.Body)
	if body != nil {
		send["body"] = body
	}
	res := Obj{"dry_run": true, "would_send": send}
	note := dryRunNote
	if r.Current != nil {
		current := normJSON(r.Current)
		res["current"] = current
		if body != nil && r.Method != "DELETE" {
			changes := diff(current, body)
			res["changes"] = changes
			if len(changes) == 0 {
				note = "The request would not change any field. " + note
			}
		}
	}
	if more := len(reqs) - 1; more > 0 {
		s := "s"
		if more == 1 {
			s = ""
		}
		note = fmt.Sprintf("The call would send %d more request%s after this one (see plan). %s", more, s, note)
	}
	res["note"] = note
	if out != nil {
		// What the tool worked out it would do: for bulk changes, every item and change.
		res["plan"] = out
	}
	return res
}

// normJSON round-trips v through JSON, so values built here (ints, structs)
// compare equal to the same values read from Emby.
func normJSON(v any) any {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out any
	if json.Unmarshal(b, &out) != nil {
		return v
	}
	return out
}

// diff lists the fields a request body would change in current, as
// {changed: {path: {from, to}}, added: {path: value}}. Fields the body leaves out
// aren't listed. Fields are named by path, such as TagItems[0].Name.
func diff(current, body any) Obj {
	changed, added := Obj{}, Obj{}
	var walk func(path string, from, to any)
	walk = func(path string, from, to any) {
		fo, fok := from.(map[string]any)
		tob, tok := to.(map[string]any)
		if fok && tok {
			keys := make([]string, 0, len(tob))
			for k := range tob {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				p := k
				if path != "" {
					p = path + "." + k
				}
				if _, ok := fo[k]; !ok {
					added[p] = tob[k]
					continue
				}
				walk(p, fo[k], tob[k])
			}
			return
		}
		fa, faok := from.([]any)
		ta, taok := to.([]any)
		if faok && taok && len(fa) == len(ta) {
			for i := range ta {
				walk(fmt.Sprintf("%s[%d]", path, i), fa[i], ta[i])
			}
			return
		}
		if !reflect.DeepEqual(from, to) {
			changed[path] = Obj{"from": from, "to": to}
		}
	}
	walk("", current, body)
	out := Obj{}
	if len(changed) > 0 {
		out["changed"] = changed
	}
	if len(added) > 0 {
		out["added"] = added
	}
	return out
}

// NoArgs is the input of tools without arguments.
type NoArgs struct{}
