package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
)

type apiError struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

type deckResponse struct {
	Pending      []Proposal    `json:"pending"`
	Stats        DeckStats     `json:"stats"`
	TasteSignals []TasteRecord `json:"taste_signals"`
}

type decideRequest struct {
	Decision   Decision `json:"decision"`
	DecisionID string   `json:"decision_id"`
	Note       string   `json:"note,omitempty"`
}

type historyResponse struct {
	Items []Proposal `json:"items"`
}

func (a *app) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/quickpick/deck", a.handleDeck)
	mux.HandleFunc("POST /api/v1/quickpick/proposals/{id}/decide", a.handleDecide)
	mux.HandleFunc("POST /api/v1/quickpick/proposals/{id}/undo", a.handleUndo)
	mux.HandleFunc("POST /api/v1/quickpick/proposals/{id}/requeue", a.handleRequeue)
	mux.HandleFunc("GET /api/v1/quickpick/history", a.handleHistory)
	mux.HandleFunc("POST /api/v1/quickpick/propose", a.handlePropose)
	return mux
}

func (a *app) handleDeck(w http.ResponseWriter, _ *http.Request) {
	store, _, _ := a.deps()
	if store == nil {
		writeJSON(w, http.StatusServiceUnavailable, apiError{Code: "unavailable", Error: "store not initialized"})
		return
	}
	pending, stats, taste, err := store.Deck()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiError{Code: "internal", Error: "failed to read deck"})
		return
	}
	if pending == nil {
		pending = []Proposal{}
	}
	writeJSON(w, http.StatusOK, deckResponse{
		Pending:      pending,
		Stats:        stats,
		TasteSignals: taste,
	})
}

func (a *app) handleDecide(w http.ResponseWriter, r *http.Request) {
	id, err := ParseProposalID(r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Code: "invalid_id", Error: err.Error()})
		return
	}
	var req decideRequest
	if err := decodeStrictJSON(w, r.Body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Code: "invalid_body", Error: err.Error()})
		return
	}
	if _, err := ParseDecision(string(req.Decision)); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Code: "invalid_decision", Error: err.Error()})
		return
	}
	did, err := ParseDecisionID(req.DecisionID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Code: "invalid_decision_id", Error: err.Error()})
		return
	}

	_, executor, _ := a.deps()
	if executor == nil {
		writeJSON(w, http.StatusServiceUnavailable, apiError{Code: "unavailable", Error: "executor not initialized"})
		return
	}
	res, err := executor.Decide(id, req.Decision, did, req.Note)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *app) handleUndo(w http.ResponseWriter, r *http.Request) {
	id, err := ParseProposalID(r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Code: "invalid_id", Error: err.Error()})
		return
	}
	_, executor, _ := a.deps()
	if executor == nil {
		writeJSON(w, http.StatusServiceUnavailable, apiError{Code: "unavailable", Error: "executor not initialized"})
		return
	}
	p, err := executor.Undo(id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (a *app) handleRequeue(w http.ResponseWriter, r *http.Request) {
	id, err := ParseProposalID(r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Code: "invalid_id", Error: err.Error()})
		return
	}
	_, executor, _ := a.deps()
	if executor == nil {
		writeJSON(w, http.StatusServiceUnavailable, apiError{Code: "unavailable", Error: "executor not initialized"})
		return
	}
	p, err := executor.Requeue(id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (a *app) handleHistory(w http.ResponseWriter, r *http.Request) {
	var filter Decision
	if raw := r.URL.Query().Get("decision"); raw != "" {
		d, err := ParseDecision(raw)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, apiError{Code: "invalid_decision", Error: err.Error()})
			return
		}
		filter = d
	}
	limit := 50
	if rawLimit := r.URL.Query().Get("limit"); rawLimit != "" {
		n, err := strconv.Atoi(rawLimit)
		if err != nil || n < 1 || n > 200 {
			writeJSON(w, http.StatusBadRequest, apiError{Code: "invalid_limit", Error: "limit must be between 1 and 200"})
			return
		}
		limit = n
	}
	store, _, _ := a.deps()
	if store == nil {
		writeJSON(w, http.StatusServiceUnavailable, apiError{Code: "unavailable", Error: "store not initialized"})
		return
	}
	items := store.History(filter, limit)
	if items == nil {
		items = []Proposal{}
	}
	writeJSON(w, http.StatusOK, historyResponse{Items: items})
}

func (a *app) handlePropose(w http.ResponseWriter, r *http.Request) {
	var in ProposeInput
	if err := decodeStrictJSON(w, r.Body, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Code: "invalid_body", Error: err.Error()})
		return
	}
	_, _, proposer := a.deps()
	if proposer == nil {
		writeJSON(w, http.StatusServiceUnavailable, apiError{Code: "unavailable", Error: "proposer not initialized"})
		return
	}
	p, err := proposer.Propose(r.Context(), in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

func decodeStrictJSON(w http.ResponseWriter, body io.ReadCloser, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, body, 32<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("expected a single JSON object")
	}
	return nil
}

func writeDomainError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		writeJSON(w, http.StatusNotFound, apiError{Code: "not_found", Error: userMessage(err)})
	case errors.Is(err, ErrAlreadyExecuting):
		writeJSON(w, http.StatusConflict, apiError{Code: "already_executing", Error: userMessage(err)})
	case errors.Is(err, ErrDuplicateProposal):
		writeJSON(w, http.StatusConflict, apiError{Code: "duplicate", Error: userMessage(err)})
	case errors.Is(err, ErrDeckFull):
		writeJSON(w, http.StatusConflict, apiError{Code: "deck_full", Error: userMessage(err)})
	case errors.Is(err, ErrInvalidTransition):
		writeJSON(w, http.StatusConflict, apiError{Code: "invalid_transition", Error: userMessage(err)})
	case errors.Is(err, ErrExpired):
		writeJSON(w, http.StatusGone, apiError{Code: "expired", Error: userMessage(err)})
	case errors.Is(err, ErrHighRiskRejected):
		writeJSON(w, http.StatusUnprocessableEntity, apiError{Code: "high_risk_rejected", Error: userMessage(err)})
	case errors.Is(err, ErrCategoryCooldown):
		writeJSON(w, http.StatusTooManyRequests, apiError{Code: "category_cooldown", Error: userMessage(err)})
	case errors.Is(err, ErrValidation), errors.Is(err, ErrBadID), errors.Is(err, ErrBadDecisionID):
		writeJSON(w, http.StatusBadRequest, apiError{Code: "invalid", Error: userMessage(err)})
	default:
		writeJSON(w, http.StatusInternalServerError, apiError{Code: "internal", Error: "internal error"})
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
