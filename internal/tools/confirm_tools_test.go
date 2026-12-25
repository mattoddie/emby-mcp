package tools

import (
	"net/http"
	"net/http/httptest"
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
		{"emby_delete_collection", map[string]any{"collection": "Christmas Classics"}, `Permanently delete the collection "Christmas Classics" (id ` + embytest.BoxSetID + `, 1 item)? Its description, artwork and tags are lost; the items themselves stay in the library. This can't be undone.`},
		{"emby_delete_playlist", map[string]any{"playlist": "Friday"}, `Permanently delete the playlist "Friday" (id ` + playlist + `, 2 items)? Its description, artwork and tags are lost; the items themselves stay in the library. This can't be undone.`},
		{"emby_refresh_item", map[string]any{"item_ids": []string{embytest.ElfID, embytest.HeatID, embytest.SeriesID}, "mode": "replace_all"}, `Download all metadata again for 3 items: "Space Station" (series, 2 items), "Elf", "Heat", and everything inside them? This overwrites every field that isn't locked: tags, edited titles and other changes made in Emby can be lost. This can't be undone.`},
		{"emby_refresh_item", map[string]any{"item_ids": []string{embytest.ElfID}, "mode": "replace_all", "replace_images": true}, `Download all metadata and images again for 1 item: "Elf"? This overwrites every field that isn't locked: tags, edited titles and other changes made in Emby can be lost. This can't be undone.`},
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

// The same goes for a playlist, and for a collection being refreshed.
func TestAsksAgainWhenContentsChange(t *testing.T) {
	var asked []string
	var h *harness
	var change func()
	h = newHarnessAnswering(t, config.AllTools(), func(q string) *mcp.ElicitResult {
		if asked = append(asked, q); len(asked) == 1 {
			change()
		}
		return accept(true)
	})
	change = func() {
		h.ok("emby_add_to_collection", map[string]any{"collection": embytest.BoxSetID, "item_ids": []string{embytest.HeatID}})
		h.ok("emby_remove_from_collection", map[string]any{"collection": embytest.BoxSetID, "item_ids": []string{embytest.ElfID}})
	}
	h.ok("emby_refresh_item", map[string]any{"item_ids": []string{embytest.BoxSetID}, "mode": "replace_all"})
	if len(asked) != 2 || !strings.Contains(asked[0], `"Christmas Classics" (collection, 1 item)`) {
		t.Errorf("refreshing a collection asked %q", asked)
	}
	asked = nil
	id := h.ok("emby_create_playlist", map[string]any{"name": "Friday", "item_ids": []string{embytest.HeatID}})["id"].(string)
	change = func() {
		h.ok("emby_add_to_playlist", map[string]any{"playlist": id, "item_ids": []string{embytest.ElfID}})
		h.ok("emby_remove_from_playlist", map[string]any{"playlist": id, "item_ids": []string{embytest.HeatID}})
	}
	h.ok("emby_delete_playlist", map[string]any{"playlist": id})
	if len(asked) != 2 || asked[0] != asked[1] {
		t.Errorf("deleting a playlist asked %q", asked)
	}
}

// Every item a collection holds counts, but not their order; a playlist's order does.
func TestDeleteQuestionRecord(t *testing.T) {
	digest := func(typ string, change func([]Obj)) string {
		holds := make([]Obj, 1200)
		for i := range holds {
			holds[i] = Obj{"Id": strconv.Itoa(i)}
		}
		change(holds)
		q, err := deleteQuestion(Obj{"Id": "1", "Type": typ, "Name": "n"}, holds)
		if err != nil {
			t.Fatal(err)
		}
		return string(q.digest())
	}
	same := func([]Obj) {}
	last := func(h []Obj) { h[1199] = Obj{"Id": "x"} }
	swap := func(h []Obj) { h[0], h[1] = h[1], h[0] }
	for typ, orderCounts := range map[string]bool{"BoxSet": false, "Playlist": true} {
		if digest(typ, same) == digest(typ, last) {
			t.Errorf("%s: another last item isn't noticed", typ)
		}
		if (digest(typ, same) != digest(typ, swap)) != orderCounts {
			t.Errorf("%s: order counts = %v, want %v", typ, !orderCounts, orderCounts)
		}
	}
}

// The handler acts on the collection the user saw, even if its name moves to another one
// right after the answer was checked.
func TestDeletesWhatWasShown(t *testing.T) {
	mock := embytest.New(t)
	reads := 0
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mock.Config.Handler.ServeHTTP(w, r)
		if r.Method == "GET" && r.URL.Query().Get("ParentId") == embytest.BoxSetID {
			if reads++; reads == 2 { // the answer's check has just read the contents
				mock.Items[embytest.BoxSetID]["Name"] = "Old"
				for _, it := range mock.Items {
					if it["Name"] == "Other" {
						it["Name"] = "Christmas Classics"
					}
				}
			}
		}
	}))
	t.Cleanup(proxy.Close)
	h := newHarnessAt(t, mock, proxy.URL, config.AllTools(), func(string) *mcp.ElicitResult { return accept(true) })
	h.ok("emby_create_collection", map[string]any{"name": "Other", "item_ids": []string{embytest.HeatID}})
	if out := h.ok("emby_delete_collection", map[string]any{"collection": "Christmas Classics"}); out["id"] != embytest.BoxSetID || reads < 2 {
		t.Errorf("deleted %v after %d reads, want %s", out, reads, embytest.BoxSetID)
	}
}

// With confirm: true on a client that can't ask, a read only the question needs can't fail the call.
func TestConfirmArgSurvivesFailedQuestion(t *testing.T) {
	h := newHarnessAnswering(t, config.AllTools(), nil)
	h.mock.Fail["GET /Users/"+embytest.AdminID+"/Items"] = 500
	refresh := map[string]any{"item_ids": []string{embytest.ElfID}, "mode": "replace_all"}
	h.fails("emby_refresh_item", refresh, "500")
	refresh["confirm"] = true
	h.ok("emby_refresh_item", refresh)
	h.ok("emby_delete_collection", map[string]any{"collection": embytest.BoxSetID, "confirm": true})
}

// A long list of single items is cut short; anything bigger is always named. Names can't pass
// for the question.
func TestRefreshQuestionText(t *testing.T) {
	var ids []string
	found := map[string]Obj{}
	for i := range 25 {
		id := strconv.Itoa(1000 + i)
		ids = append(ids, id)
		found[id] = Obj{"Name": "Film\n" + id, "Type": "Movie"}
	}
	delete(found, "1022")
	found["1023"] = Obj{"Name": "Movies", "Type": "CollectionFolder"}
	found["1024"] = Obj{"Name": "Lost", "Type": "Series", "RecursiveItemCount": float64(121)}
	got := refreshQuestion(ids, found, nil, false).Text
	if !strings.HasPrefix(got, `Download all metadata again for 25 items: id 1022 (not found), "Movies" (library), "Lost" (series, 121 items), "Film\n1000", "Film\n1001"`) || !strings.Contains(got, `"Film\n1009" and 12 more, and everything inside them?`) {
		t.Errorf("question: %s", got)
	}
}
