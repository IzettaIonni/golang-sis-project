package api

import (
	"encoding/json"
	"net/http"
	"strconv"

	"sis/task"
	"sis/worker"
)

const maxBodySize = 1 << 20

type handler struct {
	store *task.Store
	pool  *worker.Pool
}

type createRequest struct {
	Text string `json:"text"`
}

func NewHandler(store *task.Store, pool *worker.Pool) *http.ServeMux {
	h := &handler{store: store, pool: pool}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /tasks", h.createTask)
	mux.HandleFunc("GET /tasks/{id}", h.getTask)
	return mux
}

func (h *handler) createTask(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodySize)

	var req createRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}

	t, err := h.store.Create(req.Text)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	if err := h.pool.Submit(t.ID); err != nil {
		h.store.Delete(t.ID)
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}

	t, err = h.store.Get(t.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, t)
}

func (h *handler) getTask(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "task id must be a number")
		return
	}

	t, err := h.store.Get(id)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
