package tools

// The audit log (EMBY_AUDIT_LOG): one JSON line for every call of a tool that
// changes something on the Emby server.

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mattoddie/emby-mcp/internal/config"
)

// auditEntry is one line of the audit log.
type auditEntry struct {
	Time      string `json:"time"`
	Tool      string `json:"tool"`
	Arguments any    `json:"arguments"`
	Outcome   string `json:"outcome"`
	// ConfirmedBy is who agreed to a call that needed confirming: user or argument.
	ConfirmedBy string `json:"confirmed_by,omitempty"`
	Error       string `json:"error,omitempty"`
}

// auditLog writes one JSON line per call of a tool that changes things.
type auditLog struct {
	target string
	stderr io.Writer
	mu     sync.Mutex
	warned sync.Once
}

func newAuditLog(target string) *auditLog {
	if target == "" {
		return nil
	}
	return &auditLog{target: target, stderr: os.Stderr}
}

// middleware records the calls of the tools in audited whose predicate says
// the call changes something. It sits in front of the SDK's own handling, so
// calls refused for invalid arguments are recorded too.
func (l *auditLog) middleware(audited map[string]func(json.RawMessage) bool) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			call, ok := req.(*mcp.CallToolRequest)
			if method != "tools/call" || !ok || call.Params == nil {
				return next(ctx, method, req)
			}
			changes := audited[call.Params.Name]
			if changes == nil || !changes(call.Params.Arguments) {
				return next(ctx, method, req)
			}
			var confirmation string
			res, err := next(context.WithValue(ctx, confirmationKey{}, &confirmation), method, req)
			l.record(call.Params.Name, call.Params.Arguments, confirmation, res, err)
			return res, err
		}
	}
}

func (l *auditLog) record(tool string, raw json.RawMessage, confirmation string, res mcp.Result, err error) {
	defer func() {
		if r := recover(); r != nil {
			l.warn(r)
		}
	}()
	e := auditEntry{
		Time:      time.Now().UTC().Format("2006-01-02T15:04:05.000Z07:00"),
		Tool:      tool,
		Arguments: map[string]any{},
		Outcome:   "ok",
	}
	if len(raw) > 0 {
		var args any
		if json.Unmarshal(raw, &args) == nil {
			e.Arguments = redactSecrets(args)
		} else {
			e.Arguments = "[not valid JSON]"
		}
	}
	switch r, _ := res.(*mcp.CallToolResult); {
	case err != nil:
		e.Outcome, e.Error = "error", err.Error()
	case r != nil && r.IsError:
		e.Outcome = "error"
		if len(r.Content) > 0 {
			if t, ok := r.Content[0].(*mcp.TextContent); ok {
				e.Error = strings.TrimPrefix(t.Text, "Error: ")
			}
		}
	}
	switch confirmation {
	case "user", "argument":
		e.ConfirmedBy = confirmation
	case "asked":
		if e.Outcome == "ok" { // not when asking, or the call after the answer, failed
			e.Outcome = "asked_user"
		}
	case "declined":
		e.Outcome = "declined"
	}
	e.Error = redactText(e.Error)
	line, merr := json.Marshal(e)
	if merr != nil {
		l.warn(merr)
		return
	}
	l.write(string(line) + "\n")
}

func (l *auditLog) write(line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var err error
	if l.target == config.AuditLogStderr {
		_, err = io.WriteString(l.stderr, line)
	} else {
		var f *os.File
		// Opened for each entry, so a rotated or deleted log is recreated.
		if f, err = config.OpenAuditLog(l.target); err == nil {
			_, err = f.WriteString(line)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
		}
	}
	if err != nil {
		l.warn(err)
	}
}

// warn reports the first audit log failure; tool calls carry on regardless.
func (l *auditLog) warn(err any) {
	l.warned.Do(func() {
		log.Printf("emby-mcp: WARNING: could not write the audit log (%s): %v. Tool calls carry on; this warning is not repeated.", l.target, err)
	})
}

// redactSecrets copies decoded JSON with the values of passwords, tokens,
// API keys and secrets replaced by "[redacted]", also inside links and JSON strings.
func redactSecrets(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if secretKey(k) {
				if s, ok := val.(string); ok && s == "" {
					out[k] = ""
				} else if b, ok := val.(bool); ok {
					out[k] = b // HasPassword and similar flags aren't secrets
				} else {
					out[k] = "[redacted]"
				}
			} else {
				out[k] = redactSecrets(val)
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = redactSecrets(val)
		}
		return out
	case string:
		return redactText(x)
	}
	return v
}

var (
	// paramRe is a parameter of a query string, by itself or in a link, such as the API key in the
	// stream links Emby returns.
	paramRe = regexp.MustCompile(`(^|[?&](?:amp;)?)([\w.%-]+)=([^&\s"'<>]+)`)
	// userInfoRe is a user name and password in a link: http://name:password@host.
	userInfoRe = regexp.MustCompile(`(://)[^/?#@\s"'<>]+@`)
	// authKeyRe is an API key in a path: /Auth/Keys/{key}.
	authKeyRe = regexp.MustCompile(`(?i)(auth(?:/|%2f)+keys(?:/|%2f)+)(?:[^/%?\s"]|%[013-9a-f][0-9a-f]|%2[0-9a-e])+`)
)

// redactText hides the secrets in a link, a path, a query string or a string of JSON.
func redactText(s string) string {
	if t := strings.TrimSpace(s); strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[") {
		d := json.NewDecoder(strings.NewReader(t))
		d.UseNumber() // keeps long numbers as they are
		var v any
		if d.Decode(&v) == nil && !d.More() {
			before, _ := json.Marshal(v)
			if after, err := json.Marshal(redactSecrets(v)); err == nil && string(after) != string(before) {
				return string(after)
			}
			return s
		}
	}
	s = paramRe.ReplaceAllStringFunc(s, func(p string) string {
		m := paramRe.FindStringSubmatch(p)
		name, err := url.QueryUnescape(m[2])
		if err != nil {
			name = m[2]
		}
		if !secretKey(name) || m[3] == "true" || m[3] == "false" {
			return p
		}
		return m[1] + m[2] + "=[redacted]"
	})
	s = userInfoRe.ReplaceAllString(s, "${1}[redacted]@")
	return authKeyRe.ReplaceAllString(s, "${1}[redacted]")
}

func secretKey(k string) bool {
	k = strings.ToLower(k)
	switch k {
	case "pin", "profilepin", "code", "pw", "currentpw", "newpw":
		return true
	}
	for _, s := range []string{"password", "secret", "token", "apikey", "api_key", "privatekey"} {
		if strings.Contains(k, s) {
			return true
		}
	}
	return false
}

// rawRequestChanges says whether an emby_api_request call changes something:
// any method but GET. Arguments that can't be read count as a change.
func rawRequestChanges(raw json.RawMessage) bool {
	var a struct {
		Method string `json:"method"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &a) != nil {
		return true
	}
	m := strings.ToUpper(strings.TrimSpace(a.Method))
	return m != "" && m != "GET"
}
