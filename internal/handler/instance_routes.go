package handler

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/httpguard"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/google/uuid"
)

// InstanceSecretHeader carries GOFER_ADMIN_SECRET on the instance routes.
const InstanceSecretHeader = "X-Gofer-Admin-Secret"

// instanceBodyLimit bounds an instance request's body: an app or one
// account's credentials fit in a few kilobytes.
const instanceBodyLimit = 64 << 10

// RegisterInstanceRoutes serves the routes the host of a managed Gofer calls
// over its private network (httpguard.InstancePath): PUT
// /instance/providers/{provider} stores a provider app, POST
// /instance/users/{subject}/imports moves in an account the host's previous
// mail service held, and DELETE /instance/users/{subject} deletes the person.
// They take secret, GOFER_ADMIN_SECRET, in InstanceSecretHeader; with no
// secret they answer 404 and compare nothing. They need the per-user routes,
// and the managed MCP routes for the issuer whose users they make and delete.
func (h *Handler) RegisterInstanceRoutes(mux *http.ServeMux, secret string) error {
	routed := h.ownedMailbox
	if routed == nil || routed.userCredentials == nil || routed.userAccounts == nil {
		return errors.New("the instance routes need the per-user routes")
	}
	guard := instanceSecretGuard(strings.TrimSpace(secret))
	mux.Handle("PUT "+httpguard.InstancePath+"providers/{provider}", guard(routed.handleInstanceProviderPut))
	mux.Handle("POST "+httpguard.InstancePath+"users/{subject}/imports", guard(routed.handleInstanceImport))
	mux.Handle("DELETE "+httpguard.InstancePath+"users/{subject}", guard(routed.handleInstanceUserDelete))
	return nil
}

// canonicalSubject reports whether subject is a UUID in its canonical form,
// the only form the edge's issuer names a person by.
func canonicalSubject(subject string) bool {
	parsed, err := uuid.Parse(subject)
	return err == nil && parsed.String() == subject
}

// instanceSecretGuard compares digests, so neither the secret's bytes nor its
// length shape the time a wrong one takes.
func instanceSecretGuard(secret string) func(http.HandlerFunc) http.Handler {
	want := sha256.Sum256([]byte(secret))
	return func(next http.HandlerFunc) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if secret == "" {
				http.NotFound(w, r)
				return
			}
			got := sha256.Sum256([]byte(r.Header.Get(InstanceSecretHeader)))
			if subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
				writeInstanceJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, instanceBodyLimit)
			next(w, r)
		})
	}
}

func writeInstanceJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// decodeInstanceBody reads exactly one JSON object with only known fields.
func decodeInstanceBody(r *http.Request, into any) error {
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return err
	}
	if decoder.More() {
		return errors.New("one JSON object expected")
	}
	return nil
}

func (h *Handler) handleInstanceProviderPut(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
		Tenant       string `json:"tenant"`
	}
	if err := decodeInstanceBody(r, &body); err != nil {
		writeInstanceJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid-body"})
		return
	}
	app := mailauth.ProviderApp{Provider: r.PathValue("provider"), ClientID: body.ClientID, ClientSecret: body.ClientSecret, Tenant: body.Tenant}
	err := h.userCredentials.PutProviderApp(r.Context(), app)
	if errors.Is(err, mailauth.ErrInvalidProviderApp) {
		writeInstanceJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid-provider-app"})
		return
	}
	if err != nil {
		log.Printf("instance: store the %s provider app: %v", app.Provider, err)
		writeInstanceJSON(w, http.StatusInternalServerError, map[string]string{"error": "store-failed"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
