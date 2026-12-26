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
	for _, base := range []string{"/System/Restart", "/System/Shutdown", "/Users/New", "/Users/a1b2c3d4", "/Users/a1b2c3d4/Policy", "/Auth/Keys", "/Library/VirtualFolders", "/Plugins/x/Configuration", "/Devices/Delete"} {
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
	if got := tagNames(h, embytest.ElfID); got != "Christmas,Xmas" || out["done"] != false || len(asSlice(out["failed"])) != 1 {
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
