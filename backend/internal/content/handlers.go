package content

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/prog-time/tg-shop/backend/internal/auth"
	"github.com/prog-time/tg-shop/backend/internal/httpx"
	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

// Handlers is the HTTP layer for the Content Module's two read operations
// (the `content` tag in docs/api/openapi.yaml). See catalog.Handlers' doc
// comment for why it embeds openapi.Unimplemented and uses
// openapi.ServerInterfaceWrapper for parameter binding — this package
// follows the exact same pattern.
type Handlers struct {
	openapi.Unimplemented

	Service *Service
	Log     *slog.Logger
}

func (h *Handlers) log() *slog.Logger {
	if h.Log != nil {
		return h.Log
	}
	return slog.Default()
}

// Mount registers the Content Module's two storefront routes on r, applying
// the contract's top-level default `initData` security scheme via
// auth.RequireInitData — see catalog.Handlers.Mount's doc comment for why
// this doesn't migrate to openapi.HandlerWithOptions/NewStrictHandler.
func (h *Handlers) Mount(r chi.Router, botToken string) {
	wrapper := &openapi.ServerInterfaceWrapper{
		Handler:          h,
		ErrorHandlerFunc: httpx.WriteParamBindError,
	}

	r.Group(func(storefront chi.Router) {
		storefront.Use(auth.RequireInitData(botToken))
		storefront.Get("/posts", wrapper.ListPosts)
		storefront.Get("/posts/{postId}", wrapper.GetPost)
	})
}

// ListPosts implements openapi.ServerInterface (GET /posts).
func (h *Handlers) ListPosts(w http.ResponseWriter, r *http.Request, params openapi.ListPostsParams) {
	result, err := h.Service.ListPosts(r.Context(), params)
	if err != nil {
		h.log().Error("list posts failed", "err", err)
		httpx.InternalError(w, r)
		return
	}
	httpx.WriteList(w, http.StatusOK, result.Items, result.Meta)
}

// GetPost implements openapi.ServerInterface (GET /posts/{postId}).
func (h *Handlers) GetPost(w http.ResponseWriter, r *http.Request, postId openapi.PostIdOrSlug) {
	post, err := h.Service.GetPost(r.Context(), postId)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			httpx.WriteError(w, http.StatusNotFound, httpx.ErrCodeNotFound, "post not found")
			return
		}
		h.log().Error("get post failed", "err", err)
		httpx.InternalError(w, r)
		return
	}
	httpx.WriteData(w, http.StatusOK, post)
}

var _ openapi.ServerInterface = (*Handlers)(nil)
