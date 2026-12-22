// Package httpapi exposes the ledger over HTTP. It translates between JSON and
// the ledger package and holds no ownership rules of its own.
package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/annalulushi/al-augment-be/internal/ledger"
)

const maxBodyBytes = 1 << 20

// New returns the service's HTTP handler.
func New(store *ledger.Store) http.Handler {
	a := api{store}
	mux := http.NewServeMux()
	mux.Handle("POST /owners", handler(a.createOwner))
	mux.Handle("GET /owners", handler(a.listOwners))
	mux.Handle("POST /funds", handler(a.createFund))
	mux.Handle("GET /funds", handler(a.listFunds))
	mux.Handle("GET /funds/{fund}", handler(a.getFund))
	mux.Handle("GET /funds/{fund}/owners", handler(a.getOwnership))
	mux.Handle("POST /funds/{fund}/transfers", handler(a.recordTransfer))
	mux.Handle("GET /funds/{fund}/transfers", handler(a.listEntries))
	mux.Handle("POST /funds/{fund}/transfers/{transfer}/reversal", handler(a.reverseTransfer))
	mux.Handle("/", handler(func(r *http.Request) (int, any, error) {
		return 0, nil, &ledger.Error{Kind: ledger.NotFound, Code: "no_such_endpoint",
			Message: "there is no " + r.Method + " " + r.URL.Path}
	}))
	return mux
}

type api struct{ store *ledger.Store }

func (a api) createOwner(r *http.Request) (int, any, error) {
	var in struct {
		Name string `json:"name"`
	}
	if err := decode(r, &in); err != nil {
		return 0, nil, err
	}
	owner, err := a.store.CreateOwner(r.Context(), in.Name)
	return http.StatusCreated, owner, err
}

func (a api) listOwners(r *http.Request) (int, any, error) {
	owners, err := a.store.ListOwners(r.Context())
	return http.StatusOK, map[string]any{"owners": owners}, err
}

func (a api) createFund(r *http.Request) (int, any, error) {
	var in ledger.NewFund
	if err := decode(r, &in); err != nil {
		return 0, nil, err
	}
	fund, err := a.store.CreateFund(r.Context(), in)
	return http.StatusCreated, fund, err
}

func (a api) listFunds(r *http.Request) (int, any, error) {
	funds, err := a.store.ListFunds(r.Context())
	return http.StatusOK, map[string]any{"funds": funds}, err
}

func (a api) getFund(r *http.Request) (int, any, error) {
	fund, err := a.store.GetFund(r.Context(), r.PathValue("fund"))
	return http.StatusOK, fund, err
}

func (a api) getOwnership(r *http.Request) (int, any, error) {
	asOf := ledger.Date(r.URL.Query().Get("as_of"))
	ownership, err := a.store.Ownership(r.Context(), r.PathValue("fund"), asOf)
	return http.StatusOK, ownership, err
}

func (a api) recordTransfer(r *http.Request) (int, any, error) {
	var in ledger.NewTransfer
	if err := decode(r, &in); err != nil {
		return 0, nil, err
	}
	entry, created, err := a.store.RecordTransfer(r.Context(), r.PathValue("fund"), r.Header.Get("Idempotency-Key"), in)
	if created {
		return http.StatusCreated, entry, err
	}
	return http.StatusOK, entry, err // a retry: nothing new was recorded
}

func (a api) listEntries(r *http.Request) (int, any, error) {
	entries, err := a.store.ListEntries(r.Context(), r.PathValue("fund"))
	return http.StatusOK, map[string]any{"transfers": entries}, err
}

func (a api) reverseTransfer(r *http.Request) (int, any, error) {
	entry, err := a.store.ReverseTransfer(r.Context(), r.PathValue("fund"), r.PathValue("transfer"))
	return http.StatusCreated, entry, err
}

// handler turns a function's result into a JSON response.
type handler func(r *http.Request) (status int, body any, err error)

func (h handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	status, body, err := h(r)
	if err != nil {
		status, body = errorResponse(r, err)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(body); err != nil {
		slog.Error("write response", "method", r.Method, "path", r.URL.Path, "error", err)
	}
}

// badRequest is a body that could not be read as the expected JSON.
type badRequest struct{ message string }

func (e badRequest) Error() string { return e.message }

func decode(r *http.Request, into any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return badRequest{"request body is not valid: " + err.Error()}
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return badRequest{"request body must be a single JSON object"}
	}
	return nil
}

func errorResponse(r *http.Request, err error) (int, any) {
	status, code, message := http.StatusInternalServerError, "internal_error", "something went wrong; the error has been logged"

	var bad badRequest
	var refusal *ledger.Error
	switch {
	case errors.As(err, &bad):
		status, code, message = http.StatusBadRequest, "malformed_request", bad.message
	case errors.As(err, &refusal):
		code, message = refusal.Code, refusal.Message
		switch refusal.Kind {
		case ledger.Invalid:
			status = http.StatusUnprocessableEntity
		case ledger.NotFound:
			status = http.StatusNotFound
		case ledger.Conflict:
			status = http.StatusConflict
		}
	default:
		slog.Error("request failed", "method", r.Method, "path", r.URL.Path, "error", err)
	}
	return status, map[string]any{"error": map[string]string{"code": code, "message": message}}
}
