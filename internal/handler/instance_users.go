package handler

import (
	"errors"
	"log"
	"net/http"

	"github.com/cristianadrielbraun/gofer/internal/auth"
)

// handleInstanceUserDelete deletes the person the edge's issuer knows as
// {subject}, with their mailboxes, store and sealed credentials, and keeps
// the subject from being imported again. The subject is recorded first, so
// a crash leaves it recorded and a retry resumes. It answers 202 once the
// deletion is under way, its data removed after the answer, and 200 when no
// user has the subject, or no longer has.
func (h *Handler) handleInstanceUserDelete(w http.ResponseWriter, r *http.Request) {
	subject := r.PathValue("subject")
	if !canonicalSubject(subject) {
		writeInstanceJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid-subject"})
		return
	}
	verifier, worker := h.edgeVerifier(), h.removalWorker()
	if verifier == nil || worker == nil || worker.ctx.Err() != nil {
		writeInstanceJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "deletion-unavailable"})
		return
	}
	ctx := r.Context()
	if err := h.userCredentials.MarkSubjectRemoved(ctx, subject); err != nil {
		failInstanceUserDelete(w, err)
		return
	}
	result, err := h.auth.PrepareInstanceUserDeletion(ctx, verifier.issuer, subject)
	switch {
	case errors.Is(err, auth.ErrInstanceUserAbsent):
		writeInstanceJSON(w, http.StatusOK, map[string]string{"status": "absent"})
		return
	case errors.Is(err, auth.ErrAdministratorUserDeletionTargetInvalid):
		writeInstanceJSON(w, http.StatusConflict, map[string]string{"error": "not-deletable"})
		return
	case err != nil:
		failInstanceUserDelete(w, err)
		return
	}
	// A full queue still holds the durable intent, which the recovery pass
	// picks up.
	if err := worker.start(result.TargetUserID, ""); err != nil && !errors.Is(err, errUserRemovalBusy) {
		failInstanceUserDelete(w, err)
		return
	}
	writeInstanceJSON(w, http.StatusAccepted, map[string]string{"status": "deleting"})
}

// failInstanceUserDelete answers a deletion that could not be started or
// recorded; the host retries it.
func failInstanceUserDelete(w http.ResponseWriter, err error) {
	log.Printf("instance: delete a user: %v", err)
	writeInstanceJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "deletion-unavailable"})
}
