package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// trashOnly asks for ids to go to Trash alone, options being more members of
// the request.
func trashOnly(h *Handler, options string, ids ...string) *httptest.ResponseRecorder {
	var targets []messageBulkTarget
	for _, id := range ids {
		targets = append(targets, messageBulkTarget{ID: id})
	}
	named, _ := json.Marshal(targets)
	req := httptest.NewRequest(http.MethodPost, "/api/messages/delete", strings.NewReader(`{"trash_only":true`+options+`,"targets":`+string(named)+`}`))
	rec := httptest.NewRecorder()
	h.handleDeleteMessages(rec, ownerRequest(req))
	return rec
}

// With trash_only the delete action deletes nothing, whatever else the
// request asks: it moves a message to Trash or leaves it there.
func TestDeleteTrashOnlyNeverDeletes(t *testing.T) {
	h, db, _, _ := mcpWriteSession(t, MCPScopeMailOrganize)
	for _, options := range []string{"", `,"permanent":true`, `,"for_good":true`, `,"for_good":true,"permanent":true`} {
		id := mcpSaveSubject(t, db, "own-inbox", "Lunch on Friday?")
		if rec := trashOnly(h, options, id); rec.Code != http.StatusOK || mcpInFolders(t, db, id)[0] != "own-trash" {
			t.Fatalf("%q: status %d %s, the message is in %v", options, rec.Code, rec.Body, mcpInFolders(t, db, id))
		}
		rec := trashOnly(h, options, id)
		var refused deleteRefused
		if err := json.Unmarshal(rec.Body.Bytes(), &refused); err != nil || rec.Code != http.StatusConflict || fmt.Sprint(refused.InTrash) != "["+id+"]" {
			t.Fatalf("%q again: status %d %s", options, rec.Code, rec.Body)
		}
		if mcpInFolders(t, db, id)[0] != "own-trash" || mcpQueued(t, db, storage.MessageMutationDelete) != 0 {
			t.Fatalf("%q again: the message is in %v", options, mcpInFolders(t, db, id))
		}
	}
}

// A message that moves after it was looked up stays where it went, in Trash or
// elsewhere, and the others of the call stay where they were.
func TestTrashOnlyMessageThatMovesMeanwhile(t *testing.T) {
	h, db, ticket, call := mcpWriteSession(t, MCPScopeMailOrganize)
	for _, destination := range []string{"own-trash", "own-sent"} {
		t.Run(destination, func(t *testing.T) {
			lunch, report := mcpSaveSubject(t, db, "own-inbox", "Lunch on Friday?"), mcpSaveSubject(t, db, "own-inbox", "The report")
			req := ownerRequest(httptest.NewRequest(http.MethodPost, "/api/messages/delete", nil))
			judged, err := h.resolveOwnedMessageTargets(req.Context(), []messageBulkTarget{{ID: ticket}, {ID: lunch}, {ID: report}}, "", false)
			if err != nil {
				t.Fatal(err)
			}
			if _, isErr, text := call("move_messages", map[string]any{"message_ids": []string{report}, "folder_id": destination}); isErr {
				t.Fatal(text)
			}
			rec := httptest.NewRecorder()
			h.moveMessagesToTrash(req.Context(), rec, req, judged)
			var refused deleteRefused
			if err := json.Unmarshal(rec.Body.Bytes(), &refused); err != nil || rec.Code != http.StatusConflict || refused.Changed != (destination == "own-sent") {
				t.Fatalf("status %d %s", rec.Code, rec.Body)
			}
			if got := mcpInFolders(t, db, ticket, lunch, report); !slices.Equal(got, []string{"support-inbox", "own-inbox", destination}) || mcpQueued(t, db, storage.MessageMutationDelete) != 0 {
				t.Fatalf("the messages are in %v", got)
			}
		})
	}
}

// Calls for one conversation at once, each naming another of its messages, take
// it to Trash and never further.
func TestTrashOnlyConversationRace(t *testing.T) {
	h, db, _, _ := mcpWriteSession(t, MCPScopeMailOrganize)
	for round := range 5 {
		ids := []string{mcpSaveSubject(t, db, "own-inbox", "Lunch"), mcpSaveSubject(t, db, "own-inbox", "Re: Lunch"), mcpSaveSubject(t, db, "own-inbox", "Re: Lunch")}
		if _, err := db.Write().ExecContext(t.Context(), `UPDATE messages SET thread_id = ? WHERE id IN (?, ?, ?)`, fmt.Sprintf("lunch-%d", round), ids[0], ids[1], ids[2]); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		codes := make([]int, len(ids))
		for i, id := range ids {
			wg.Go(func() {
				req := httptest.NewRequest(http.MethodPost, "/api/messages/delete", strings.NewReader(`{"trash_only":true,"targets":[{"id":"`+id+`","thread":true}]}`))
				rec := httptest.NewRecorder()
				h.handleDeleteMessages(rec, ownerRequest(req))
				codes[i] = rec.Code
			})
		}
		wg.Wait()
		slices.Sort(codes)
		if got := mcpInFolders(t, db, ids...); !slices.Equal(got, []string{"own-trash", "own-trash", "own-trash"}) || !slices.Equal(codes, []int{200, 409, 409}) || mcpQueued(t, db, storage.MessageMutationDelete) != 0 {
			t.Fatalf("answers %v, the conversation is in %v", codes, got)
		}
	}
}

// Calls for the same message at once move it once, and none deletes it.
func TestTrashOnlyCallsRace(t *testing.T) {
	h, db, _, _ := mcpWriteSession(t, MCPScopeMailOrganize)
	for range 10 {
		id := mcpSaveSubject(t, db, "own-inbox", "Lunch on Friday?")
		answers := make([]*httptest.ResponseRecorder, 4)
		var wg sync.WaitGroup
		for i := range answers {
			wg.Go(func() { answers[i] = trashOnly(h, "", id) })
		}
		wg.Wait()
		moved := 0
		for _, rec := range answers {
			switch rec.Code {
			case http.StatusOK:
				moved++
			case http.StatusConflict:
			default:
				t.Errorf("status %d %s", rec.Code, rec.Body)
			}
		}
		if moved != 1 || mcpInFolders(t, db, id)[0] != "own-trash" || mcpQueued(t, db, storage.MessageMutationDelete) != 0 {
			t.Fatalf("%d calls moved the message, now in %v", moved, mcpInFolders(t, db, id))
		}
	}
}
