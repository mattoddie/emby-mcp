package tools

import (
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mattoddie/emby-mcp/internal/config"
	"github.com/mattoddie/emby-mcp/internal/emby/embytest"
)

// Every tool that asks says what is lost, and changes nothing on a no.
func TestToolsAskFirst(t *testing.T) {
	var asked []string
	h := newHarnessAnswering(t, config.AllTools(), func(q string) *mcp.ElicitResult {
		asked = append(asked, q)
		return &mcp.ElicitResult{Action: "decline"}
	})
	playlist := h.ok("emby_create_playlist", map[string]any{"name": "Friday", "item_ids": []string{embytest.HeatID, embytest.ElfID}})["id"].(string)
	writes := h.mock.Writes()
	covered := map[string]bool{}
	for _, tc := range []struct {
		tool     string
		args     map[string]any
		question string
	}{
		{"emby_delete_collection", map[string]any{"collection": "Christmas Classics"}, `Permanently delete the collection "Christmas Classics" (id ` + embytest.BoxSetID + `, 1 item)? The items themselves stay in the library. This can't be undone.`},
		{"emby_delete_playlist", map[string]any{"playlist": "Friday"}, `Permanently delete the playlist "Friday" (id ` + playlist + `, 2 items)? The items themselves stay in the library. This can't be undone.`},
		{"emby_refresh_item", map[string]any{"item_ids": []string{embytest.ElfID, embytest.HeatID}, "mode": "replace_all"}, `Download all metadata again for 2 items ("Elf", "Heat") and everything inside them, overwriting every field that isn't locked? Tags, edited titles and other changes made in Emby can be lost. This can't be undone.`},
		{"emby_refresh_item", map[string]any{"item_ids": []string{embytest.ElfID}, "mode": "replace_all", "replace_images": true}, `Download all metadata and images again for 1 item ("Elf") and everything inside it, overwriting every field that isn't locked? Tags, edited titles and other changes made in Emby can be lost. This can't be undone.`},
	} {
		covered[tc.tool] = true
		asked = nil
		if out := h.ok(tc.tool, tc.args); out["user_answer"] != "decline" || out["done"] != false {
			t.Errorf("%s: %v", tc.tool, out)
		}
		if len(asked) != 1 || asked[0] != tc.question {
			t.Errorf("%s asked %q\nwant %q", tc.tool, asked, tc.question)
		}
		// Dry runs never ask.
		tc.args["dry_run"] = true
		if h.ok(tc.tool, tc.args); len(asked) != 1 {
			t.Errorf("%s: a dry run asked", tc.tool)
		}
	}
	if n := h.mock.Writes(); n != writes {
		t.Errorf("%d changes sent without a yes", n-writes)
	}
	for name, tool := range h.tools() {
		props, _ := tool.InputSchema.(map[string]any)["properties"].(map[string]any)
		_, asks := props[confirmKey]
		if asks != covered[name] {
			t.Errorf("%s: asks %v, covered by this test %v", name, asks, covered[name])
		}
		if strings.Contains(name, "_delete_") && !asks {
			t.Errorf("%s is a delete tool but doesn't ask: register it with addConfirmed", name)
		}
	}
}

func TestYesDeletes(t *testing.T) {
	asked := 0
	h := newHarnessAnswering(t, config.AllTools(), func(string) *mcp.ElicitResult { asked++; return accept(true) })
	if out := h.ok("emby_delete_collection", map[string]any{"collection": embytest.BoxSetID}); out["done"] != true || asked != 1 {
		t.Errorf("asked %d times: %v", asked, out)
	}
	h.ok("emby_refresh_item", map[string]any{"item_ids": []string{embytest.ElfID}, "mode": "replace_all"})
	if asked != 2 || len(h.mock.Calls("POST /Items/"+embytest.ElfID+"/Refresh")) != 1 {
		t.Errorf("refresh: asked %d times", asked)
	}
}

// Nothing to confirm, or a call that would be refused: the user isn't bothered.
func TestNoNeedlessQuestions(t *testing.T) {
	h := newHarnessAnswering(t, config.AllTools(), func(q string) *mcp.ElicitResult {
		t.Errorf("asked %q", q)
		return accept(true)
	})
	h.ok("emby_refresh_item", map[string]any{"item_ids": []string{embytest.ElfID}})
	h.ok("emby_refresh_item", map[string]any{"item_ids": []string{embytest.ElfID}, "mode": "scan"})
	h.fails("emby_refresh_item", map[string]any{"item_ids": []string{"../x"}, "mode": "replace_all"}, "ID")
	h.fails("emby_delete_collection", map[string]any{"collection": embytest.ElfID}, "not a collection")
	h.fails("emby_delete_playlist", map[string]any{"playlist": embytest.ElfID}, "not a playlist")
}

// A yes counts for the collection as it was shown.
func TestAsksAgainWhenCollectionChanges(t *testing.T) {
	var asked []string
	var h *harness
	h = newHarnessAnswering(t, config.AllTools(), func(q string) *mcp.ElicitResult {
		if asked = append(asked, q); len(asked) == 1 {
			h.ok("emby_add_to_collection", map[string]any{"collection": embytest.BoxSetID, "item_ids": []string{embytest.HeatID}})
			h.ok("emby_remove_from_collection", map[string]any{"collection": embytest.BoxSetID, "item_ids": []string{embytest.ElfID}})
		}
		return accept(true)
	})
	h.ok("emby_delete_collection", map[string]any{"collection": embytest.BoxSetID})
	if len(asked) != 2 || asked[0] != asked[1] { // same count, other item
		t.Fatalf("asked %q, want the same question again", asked)
	}
}

// A long list is cut short, with the full count first; names can't pass for the question.
func TestRefreshQuestionText(t *testing.T) {
	var ids []string
	found := map[string]Obj{}
	for i := range 25 {
		id := strconv.Itoa(1000 + i)
		ids = append(ids, id)
		found[id] = Obj{"Name": "Film\n" + id}
	}
	delete(found, "1001")
	got := refreshQuestion(ids, found, false).Text
	if !strings.HasPrefix(got, `Download all metadata again for 25 items ("Film\n1000", id 1001, "Film\n1002"`) || !strings.Contains(got, `"Film\n1009" and 15 more)`) {
		t.Errorf("question: %s", got)
	}
}
