package httpx

import (
	"encoding/json"
	"net/http"
)

// dataEnvelope is the wire shape of the contract's unified success envelope
// for a single resource: { "data": ... }.
type dataEnvelope struct {
	Data any `json:"data"`
}

// WriteData writes the unified `{ "data": ... }` success envelope with the
// given HTTP status. It is the single-resource counterpart to WriteError —
// every handler should use one or the other, never hand-roll the envelope.
func WriteData(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(dataEnvelope{Data: data})
}

// listEnvelope is the wire shape of the contract's unified success envelope
// for a collection: { "data": [...], "meta": {...} }.
type listEnvelope struct {
	Data any `json:"data"`
	Meta any `json:"meta"`
}

// WriteList writes the unified `{ "data": [...], "meta": {...} }` success
// envelope. It is the list counterpart to WriteData, added alongside the
// first list endpoints that need it (catalog's listCategories/listProducts
// and content's listPosts, issue #6) — meta is typically an
// openapi.PaginationMeta, but any JSON-marshalable value is accepted so this
// stays independent of any one domain package.
func WriteList(w http.ResponseWriter, status int, data any, meta any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(listEnvelope{Data: data, Meta: meta})
}
