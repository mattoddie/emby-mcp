package tools

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattoddie/emby-mcp/internal/config"
	"github.com/mattoddie/emby-mcp/internal/emby"
	"github.com/mattoddie/emby-mcp/internal/emby/embytest"
)

// changesSent lists the requests other than GET that reached Emby since the last call.
func changesSent(h *harness) []string {
	var out []string
	for _, r := range h.mock.Requests {
		if r.Method != http.MethodGet {
			out = append(out, r.Method+" "+r.Path)
		}
	}
	h.mock.Requests = nil
	return out
}

// Emby ignores empty path segments and a .json or .xml ending, and also answers under
// /emby/emby and /mediabrowser, so each request can be written in several ways.
func pathSpellings(p string) []string {
	return []string{p, p + "/", p + "%2F", p + ".json", p + ".XML", p + ".json/", "/emby" + p, "/emby/emby" + p, "/mediabrowser" + p, "/emby/mediabrowser" + p + "/", strings.ToUpper(p)}
}

func TestRawNeverDeletesMedia(t *testing.T) {
	for name, opts := range map[string]config.Tools{"writes": writable(), "deletes": config.AllTools()} {
		h := newHarness(t, opts)
		for _, base := range []string{"/Items/101/Delete", "/Items/Delete", "/LiveTv/Recordings/5/Delete"} {
			for _, p := range pathSpellings(base) {
				h.fails("emby_api_request", map[string]any{"method": "POST", "path": p, "query": map[string]any{"Ids": "101"}}, "never deletes")
			}
		}
		for _, base := range []string{"/Items/101", "/Items", "/LiveTv/Recordings/5"} {
			for _, p := range pathSpellings(base) {
				h.fails("emby_api_request", map[string]any{"method": "DELETE", "path": p}, "never deletes")
			}
		}
		if got := changesSent(h); len(got) > 0 {
			t.Errorf("%s: reached Emby: %v", name, got)
		}
	}
}

func TestRawDangerousPathSpellings(t *testing.T) {
	h := newHarness(t, writable())
	for _, base := range []string{"/System/Restart", "/System/Shutdown", "/Users/New", "/Users/a1b2c3d4", "/Users/a1b2c3d4/Policy", "/Users/a1b2c3d4/Authenticate", "/Users/ForgotPassword/Pin", "/Startup/User", "/Auth/Keys", "/Library/VirtualFolders", "/Plugins/x/Configuration", "/Devices/Delete"} {
		for _, p := range pathSpellings(base) {
			h.fails("emby_api_request", map[string]any{"method": "POST", "path": p}, "EMBY_ALLOW_DELETES")
		}
	}
	if got := changesSent(h); len(got) > 0 {
		t.Errorf("reached Emby: %v", got)
	}
	// Requests that only start like those still work, and a trailing slash is dropped.
	h.ok("emby_api_request", map[string]any{"method": "POST", "path": "/Library/Refresh/"})
	if got := changesSent(h); len(got) != 1 || got[0] != "POST /Library/Refresh" {
		t.Errorf("sent %v", got)
	}
}

func TestSecretsStayOutOfTheLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	opts := config.AllTools()
	opts.AuditLog = path
	h := newHarness(t, opts)
	const secret = "s3krit"
	for _, args := range []map[string]any{
		{"method": "POST", "path": "/Users/a1b2c3d4/Password", "body": map[string]any{"CurrentPw": secret, "NewPw": secret}},
		{"method": "POST", "path": "/Users/a1b2c3d4/Password", "body": `{"NewPw":"` + secret + `"}`},
		{"method": "POST", "path": "/Users/AuthenticateByName", "body": map[string]any{"Username": "sam", "Pw": secret}},
		{"method": "POST", "path": "/Users/a1b2c3d4/Configuration", "body": map[string]any{"ProfilePin": secret}},
		{"method": "POST", "path": "/Auth/Keys/" + secret + "/Delete"},
		{"method": "DELETE", "path": "/auth%2Fkeys/" + secret},
		{"method": "POST", "path": "/LiveTv/TunerHosts", "body": map[string]any{"Url": "http://192.0.2.10/list?user=a&api_key=" + secret}},
	} {
		for _, dry := range []bool{true, false} {
			args["dry_run"] = dry
			text, _ := h.call("emby_api_request", args)
			if dry && strings.Contains(text, secret) {
				t.Errorf("the preview of %v shows the secret: %s", args["path"], text)
			}
		}
	}
	log, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(log)), "\n") {
		if strings.Contains(line, secret) {
			t.Errorf("logged: %s", line)
		}
	}
	if !strings.Contains(string(log), "sam") || !strings.Contains(string(log), "/Auth/Keys/") {
		t.Error("the log lost ordinary values")
	}
}

func TestRedactSecretsInValues(t *testing.T) {
	b, _ := json.Marshal(redactSecrets(map[string]any{
		"TranscodingUrl": "/videos/1/master.m3u8?DeviceId=d1&api_key=s3krit&Static=true", "ProfilePin": "s3krit", "Pw": "s3krit",
		"Overview": "The key=value of life: a pin, a code and a token gesture", "Name": "Spin",
	}))
	s := string(b)
	if strings.Contains(s, "s3krit") {
		t.Errorf("kept a secret: %s", s)
	}
	for _, want := range []string{"DeviceId=d1", "Static=true", "The key=value of life: a pin, a code and a token gesture", `"Name":"Spin"`} {
		if !strings.Contains(s, want) {
			t.Errorf("lost %q: %s", want, s)
		}
	}
}

func TestRawRedactsResults(t *testing.T) {
	h := newHarness(t, readOnly())
	id := h.mock.Add(map[string]any{"Name": "x", "Type": "Movie", "AccessToken": "s3krit"})
	text, isErr := h.call("emby_api_request", map[string]any{"path": "/Users/" + embytest.AdminID + "/Items/" + id})
	if isErr || strings.Contains(text, "s3krit") || !strings.Contains(text, "[redacted]") {
		t.Errorf("got %s", text)
	}
}

func tagNames(h *harness, id string) string { return strings.Join(emby.Tags(h.mock.Items[id]), ",") }

func TestRenameTagKeepsTagWhenAddFails(t *testing.T) {
	h := newHarness(t, writable())
	h.mock.Fail["POST /Items/"+embytest.ElfID+"/Tags/Add"] = 500
	out := h.ok("emby_rename_tag", map[string]any{"from": "Christmas", "to": "Xmas"})
	if got := tagNames(h, embytest.ElfID); got != "Christmas" {
		t.Errorf("tags now %q", got)
	}
	if out["done"] != false || len(asSlice(out["failed"])) != 1 || len(asSlice(out["changed"])) != 0 {
		t.Errorf("result: %v", out)
	}

	// A change of case has to remove the old spelling first; if the new one can't be added,
	// the result says the tag is gone.
	h.mock.Fail["POST /Items/"+embytest.InceptionID+"/Tags/Add"] = 500
	out = h.ok("emby_rename_tag", map[string]any{"from": "Heist", "to": "HEIST"})
	if text := fmt.Sprint(out["failed"]); out["done"] != false || !strings.Contains(text, `"Heist" was removed`) {
		t.Errorf("result: %v", out)
	}

	// When only the second step fails, both tags stay, and that isn't a success either.
	h = newHarness(t, writable())
	h.mock.Fail["POST /Items/"+embytest.ElfID+"/Tags/Delete"] = 500
	out = h.ok("emby_rename_tag", map[string]any{"from": "Christmas", "to": "Xmas"})
	if got := tagNames(h, embytest.ElfID); got != "Christmas,Xmas" || out["done"] != false || len(asSlice(out["failed"])) != 1 || len(asSlice(out["changed"])) != 0 {
		t.Errorf("tags %q, result %v", got, out)
	}
}

func asSlice(v any) []any { s, _ := v.([]any); return s }

func TestRenameTagSaysWhenTheListIsCut(t *testing.T) {
	h := newHarness(t, writable())
	var last string
	for i := 0; i < 150; i++ {
		last = h.mock.Add(map[string]any{"Name": fmt.Sprint("Film ", i), "Type": "Movie", "TagItems": []any{map[string]any{"Name": "old", "Id": 1.0}}})
	}
	h.mock.Fail["POST /Items/"+last+"/Tags/Add"] = 500
	out := h.ok("emby_rename_tag", map[string]any{"from": "old", "to": "new"})
	if len(asSlice(out["changed"])) != 100 || !strings.Contains(fmt.Sprint(out["changed_note"]), "100 of 149") || len(asSlice(out["failed"])) != 1 {
		t.Errorf("changed %d, note %v, failed %v", len(asSlice(out["changed"])), out["changed_note"], out["failed"])
	}
	// The bulk tag tools show failures even when they come after the first 100 items.
	var ids []string
	for i := 1001; i <= 1150; i++ {
		ids = append(ids, fmt.Sprint(i))
	}
	out = h.ok("emby_add_tags", map[string]any{"item_ids": ids, "tags": []string{"more"}})
	if !strings.Contains(fmt.Sprint(out["items"]), last) {
		t.Errorf("the failed item isn't listed: %v", out["items_note"])
	}
}

func TestNamesMustMatchExactly(t *testing.T) {
	h := newHarness(t, config.AllTools())
	for tool, args := range map[string]map[string]any{
		"emby_delete_collection": {"collection": "Classics", "confirm": true},
		"emby_add_to_collection": {"collection": "Classics", "item_ids": []string{"103"}},
		"emby_delete_playlist":   {"playlist": "marathon", "confirm": true},
		"emby_update_item":       {"item": "Alone", "overview": "x"},
	} {
		h.fails(tool, args, "did you mean")
	}
	if got := changesSent(h); len(got) > 0 {
		t.Errorf("sent %v", got)
	}
	h.ok("emby_update_item", map[string]any{"item": "home alone", "overview": "x"})
}

func TestUnwatchPartWatchedSeries(t *testing.T) {
	h := newHarness(t, writable())
	out := h.ok("emby_set_played", map[string]any{"item_ids": []string{embytest.SeriesID, embytest.ElfID}, "played": false})
	if got := changesSent(h); len(got) != 1 || !strings.Contains(got[0], embytest.SeriesID) {
		t.Errorf("sent %v, result %v", got, out)
	}
}

func TestCreateReportsWhatWasMade(t *testing.T) {
	h := newHarness(t, writable())
	h.mock.Fail["GET /Users/"+embytest.AdminID+"/Items/1001"] = 500
	out := h.ok("emby_create_collection", map[string]any{"name": "Winter", "overview": "Cold ones"})
	if !strings.Contains(fmt.Sprint(out["note"]), "description failed") {
		t.Errorf("result %v", out)
	}
	out = h.ok("emby_create_playlist", map[string]any{"name": "Two", "item_ids": []string{"101", "101", "102"}})
	if out["items"] != 2.0 {
		t.Errorf("items %v, want 2", out["items"])
	}
}

// deleteContainer checks the type itself, because deleting anything else deletes its files.
func TestDeleteContainerRefusesMedia(t *testing.T) {
	h := newHarness(t, config.AllTools())
	client, err := emby.New(config.Emby{URL: h.mock.URL, APIKey: embytest.APIKey})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := deleteContainer(t.Context(), &Context{Client: client}, Obj{"Id": "101", "Name": "Elf", "Type": "Movie"}); err == nil {
		t.Error("deleted a film")
	}
	if got := changesSent(h); len(got) > 0 {
		t.Errorf("sent %v", got)
	}
}

// Saving replaces an item's metadata, so an item that was only partly read isn't saved.
func TestPartlyReadItemsAreNotSaved(t *testing.T) {
	h := newHarness(t, writable())
	delete(h.mock.Items[embytest.ElfID], "People")
	h.fails("emby_update_item", map[string]any{"item": embytest.ElfID, "overview": "x"}, "People")
	out := h.ok("emby_add_tags", map[string]any{"item_ids": []string{embytest.ElfID}, "tags": []string{"New"}, "lock": true})
	if out["done"] != false || !strings.Contains(fmt.Sprint(out["items"]), "People") {
		t.Errorf("result %v", out)
	}
	if got := changesSent(h); len(got) != 1 || !strings.HasSuffix(got[0], "/Tags/Add") {
		t.Errorf("sent %v", got)
	}
}

// A removal whose answer never came may have been made, so a change of case still adds the new
// spelling. If the old one is still there, nothing is added and the item is a failure.
func TestRenameTagCaseAfterUnclearRemoval(t *testing.T) {
	h := newHarness(t, writable())
	h.mock.FailLate["POST /Items/"+embytest.InceptionID+"/Tags/Delete"] = 504
	out := h.ok("emby_rename_tag", map[string]any{"from": "Heist", "to": "HEIST"})
	if got := tagNames(h, embytest.InceptionID); got != "mind-bending,HEIST" {
		t.Errorf("tags now %q", got)
	}
	if out["done"] != true || len(asSlice(out["changed"])) != 1 || out["failed"] != nil {
		t.Errorf("result: %v", out)
	}

	h = newHarness(t, writable())
	h.mock.Fail["POST /Items/"+embytest.InceptionID+"/Tags/Delete"] = 504
	out = h.ok("emby_rename_tag", map[string]any{"from": "Heist", "to": "HEIST"})
	if got := tagNames(h, embytest.InceptionID); got != "mind-bending,Heist" || out["done"] != false || len(asSlice(out["failed"])) != 1 || len(asSlice(out["changed"])) != 0 {
		t.Errorf("tags %q, result %v", got, out)
	}
	if strings.Contains(fmt.Sprint(out["failed"]), "neither") {
		t.Errorf("says the tag is gone: %v", out)
	}
}

// When the second step can't start, the result says what the first one did.
func TestRenameTagStoppedHalfway(t *testing.T) {
	for _, c := range []struct{ from, to, item, first, want string }{
		{"Christmas", "Xmas", embytest.ElfID, "/Tags/Add", `"Xmas" was added, but "Christmas" couldn't be removed`},
		{"Heist", "HEIST", embytest.InceptionID, "/Tags/Delete", `"Heist" was removed, but "HEIST" couldn't be added`},
	} {
		h := newHarness(t, writable())
		h.mock.Hook = func(method, path string) {
			if method == "POST" && strings.HasSuffix(path, c.first) {
				h.mock.Fail["GET /Users/"+embytest.AdminID+"/Items"] = 500
			}
		}
		text, isErr := h.call("emby_rename_tag", map[string]any{"from": c.from, "to": c.to})
		text = strings.NewReplacer(`\"`, `"`, `": `, `":`).Replace(text)
		if !isErr || !strings.Contains(text, c.want) || !strings.Contains(text, `"id":"`+c.item+`"`) || !strings.Contains(text, `"done":false`) || !strings.Contains(text, `"changed_count":0`) {
			t.Errorf("%s: %s", c.from, text)
		}
	}
}

// Emby compares paths the way people read them, so invisible characters inside a word don't count.
func TestRawChangesNeedPlainPaths(t *testing.T) {
	h := newHarness(t, config.AllTools())
	for _, p := range []string{"/Items/101/Dele%C2%ADte", "/Items/101/Delete%20", "/It%E2%80%8Bems/101/Delete", "/System/Shut\u00addown", "/System/Shutdown%C2%A0"} {
		h.fails("emby_api_request", map[string]any{"method": "POST", "path": p}, "plain letters")
	}
	h.fails("emby_api_request", map[string]any{"method": "DELETE", "path": "/It%C2%ADems/101"}, "plain letters")
	if got := changesSent(h); len(got) > 0 {
		t.Errorf("reached Emby: %v", got)
	}
	// Reading by name still works with spaces and accents.
	if text, _ := h.call("emby_api_request", map[string]any{"path": "/Persons/Zo\u00eb Example"}); strings.Contains(text, "plain letters") {
		t.Errorf("refused a read: %s", text)
	}
}

// Results are redacted, so sending one back would replace the real password.
func TestRawRefusesRedactedValues(t *testing.T) {
	h := newHarness(t, config.AllTools())
	for _, args := range []map[string]any{
		{"method": "POST", "path": "/Users/a1b2c3d4/Configuration", "body": map[string]any{"ProfilePin": "[redacted]"}},
		{"method": "POST", "path": "/LiveTv/TunerHosts", "body": []any{map[string]any{"Url": "http://192.0.2.10/list?password=[redacted]&type=m3u"}}},
		{"method": "POST", "path": "/Library/Refresh", "query": map[string]any{"api_key": "[redacted]"}},
	} {
		h.fails("emby_api_request", args, "[redacted]")
	}
	if got := changesSent(h); len(got) > 0 {
		t.Errorf("reached Emby: %v", got)
	}
}

func TestRedactText(t *testing.T) {
	for in, want := range map[string]string{
		"Pw=s3krit":                                 "Pw=[redacted]",
		"api_key=s3krit&Static=true":                "api_key=[redacted]&Static=true",
		"/x?a=1&NewPw=s3krit&ProfilePin=s3krit":     "/x?a=1&NewPw=[redacted]&ProfilePin=[redacted]",
		"/x?X-Emby-Token=s3krit&token=s3krit&b=2":   "/x?X-Emby-Token=[redacted]&token=[redacted]&b=2",
		"/x?X-MediaBrowser-Token=s3krit":            "/x?X-MediaBrowser-Token=[redacted]",
		"/x?password=s3krit&access_token=s3krit":    "/x?password=[redacted]&access_token=[redacted]",
		"<a href=\"/x?a=1&amp;api_key=s3krit\"/>":   "<a href=\"/x?a=1&amp;api_key=[redacted]\"/>",
		"/x?api%5Fkey=s3krit":                       "/x?api%5Fkey=[redacted]",
		"http://sam:s3krit@192.0.2.10/a":            "http://[redacted]@192.0.2.10/a",
		"/Auth/Keys/%73ecret/Delete":                "/Auth/Keys/[redacted]/Delete",
		"auth%2Fkeys%2Fs3krit":                      "auth%2Fkeys%2F[redacted]",
		"/x?HasPassword=true&Name=Sam":              "/x?HasPassword=true&Name=Sam",
		"see http://192.0.2.10/a and sam@b.example": "see http://192.0.2.10/a and sam@b.example",
		// JSON with nothing to hide stays exactly as it was.
		`{"b": 12345678901234567890, "a": [1.0]}`:  `{"b": 12345678901234567890, "a": [1.0]}`,
		`{"Pw":"s3krit","n":12345678901234567890}`: `{"Pw":"[redacted]","n":12345678901234567890}`,
	} {
		if got := redactText(in); got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}
}

func TestRawDryRunHidesQuerySecrets(t *testing.T) {
	h := newHarness(t, config.AllTools())
	text, _ := h.call("emby_api_request", map[string]any{"method": "POST", "path": "/Library/Refresh", "query": map[string]any{"Pw": "s3krit"}, "dry_run": true})
	if strings.Contains(text, "s3krit") || !strings.Contains(text, "Pw=[redacted]") {
		t.Errorf("got %s", text)
	}
}

// An exact title is found even when many others contain it.
func TestExactNameAmongManyMatches(t *testing.T) {
	h := newHarness(t, writable())
	for i := 0; i < 60; i++ {
		h.mock.Add(map[string]any{"Name": fmt.Sprintf("Quiet %02d", i), "Type": "Movie"})
	}
	id := h.mock.Add(map[string]any{"Name": "Quiet", "Type": "Movie"})
	if out := h.ok("emby_get_item", map[string]any{"item": "quiet"}); out["id"] != id {
		t.Errorf("found %v, want %s", out["id"], id)
	}
}
