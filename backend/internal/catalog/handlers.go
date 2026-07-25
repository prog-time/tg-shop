package catalog

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/prog-time/tg-shop/backend/internal/auth"
	"github.com/prog-time/tg-shop/backend/internal/httpx"
	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

// Handlers is the HTTP layer for the Catalog Module's five read operations
// (the `catalog` tag in docs/api/openapi.yaml): decoding requests and
// encoding responses to match the contract's wire shapes and error envelope
// exactly. All business logic lives in Service; Handlers never touches
// PostgreSQL or Redis directly.
//
// Handlers embeds openapi.Unimplemented so a *Handlers satisfies the full,
// 79-operation openapi.ServerInterface — required to hand it to
// openapi.ServerInterfaceWrapper below, which is what actually does the
// query/path parameter binding (page/limit/sort/category_id/price_gte/
// price_lte/in_stock/facet/parent_id) instead of this package hand-parsing
// r.URL.Query() itself. Mount only ever registers routes for the five
// methods overridden below, so Unimplemented's 501 body for every other
// operation is unreachable in practice — this is not a step toward mounting
// the other 74 operations here, see Mount's doc comment.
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

// Mount registers the Catalog Module's five storefront routes on r, applying
// the contract's top-level default `initData` security scheme
// (docs/api/openapi.yaml) via auth.RequireInitData — the same middleware
// GET /me (internal/auth) already uses. Every other operation stays on the
// `/*` 501 catch-all in cmd/api/main.go; this intentionally does not migrate
// to openapi.HandlerWithOptions/NewStrictHandler, which would mount all 79
// operations at once and require a separate, larger refactor of how
// cmd/api/main.go composes domain routers.
func (h *Handlers) Mount(r chi.Router, botToken string) {
	wrapper := &openapi.ServerInterfaceWrapper{
		Handler:          h,
		ErrorHandlerFunc: httpx.WriteParamBindError,
	}

	r.Group(func(storefront chi.Router) {
		storefront.Use(auth.RequireInitData(botToken))
		storefront.Get("/categories", wrapper.ListCategories)
		storefront.Get("/categories/{categoryId}", wrapper.GetCategory)
		storefront.Get("/categories/{categoryId}/facets", wrapper.GetCategoryFacets)
		storefront.Get("/products", wrapper.ListProducts)
		storefront.Get("/products/{productId}", wrapper.GetProduct)
	})
}

// writeValidationError translates a *ValidationError into the contract's
// unified 400 VALIDATION_ERROR envelope. Shared by every handler below that
// can receive one from Service (currently only ListProducts).
func writeValidationError(w http.ResponseWriter, err *ValidationError) {
	httpx.WriteError(w, http.StatusBadRequest, httpx.ErrCodeValidation, "invalid request parameters",
		httpx.ErrorDetail{Field: err.Field, Issue: err.Issue})
}

// ListCategories implements openapi.ServerInterface (GET /categories).
func (h *Handlers) ListCategories(w http.ResponseWriter, r *http.Request, params openapi.ListCategoriesParams) {
	result, err := h.Service.ListCategories(r.Context(), params)
	if err != nil {
		h.log().Error("list categories failed", "err", err)
		httpx.InternalError(w, r)
		return
	}
	httpx.WriteList(w, http.StatusOK, result.Items, result.Meta)
}

// GetCategory implements openapi.ServerInterface (GET /categories/{categoryId}).
func (h *Handlers) GetCategory(w http.ResponseWriter, r *http.Request, categoryId openapi.CategoryIdOrSlug) {
	category, err := h.Service.GetCategory(r.Context(), categoryId)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			httpx.WriteError(w, http.StatusNotFound, httpx.ErrCodeNotFound, "category not found")
			return
		}
		h.log().Error("get category failed", "err", err)
		httpx.InternalError(w, r)
		return
	}
	httpx.WriteData(w, http.StatusOK, category)
}

// categoryFacetsDataWire mirrors GetCategoryFacets200JSONResponse.Data's
// anonymous struct shape (internal/openapi/openapi.gen.go) field-for-field —
// oapi-codegen generates that nested `price_range` object inline rather than
// as a named schema, so there is no exported type to reuse here.
type categoryFacetsDataWire struct {
	Facets     []openapi.Facet `json:"facets"`
	PriceRange struct {
		Max openapi.Money `json:"max"`
		Min openapi.Money `json:"min"`
	} `json:"price_range"`
}

// GetCategoryFacets implements openapi.ServerInterface
// (GET /categories/{categoryId}/facets).
func (h *Handlers) GetCategoryFacets(w http.ResponseWriter, r *http.Request, categoryId openapi.CategoryIdOrSlug) {
	result, err := h.Service.GetCategoryFacets(r.Context(), categoryId)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			httpx.WriteError(w, http.StatusNotFound, httpx.ErrCodeNotFound, "category not found")
			return
		}
		h.log().Error("get category facets failed", "err", err)
		httpx.InternalError(w, r)
		return
	}

	data := categoryFacetsDataWire{Facets: result.Facets}
	data.PriceRange.Min = result.PriceMin
	data.PriceRange.Max = result.PriceMax
	httpx.WriteData(w, http.StatusOK, data)
}

// ListProducts implements openapi.ServerInterface (GET /products).
func (h *Handlers) ListProducts(w http.ResponseWriter, r *http.Request, params openapi.ListProductsParams) {
	result, err := h.Service.ListProducts(r.Context(), params)
	if err != nil {
		var ve *ValidationError
		if errors.As(err, &ve) {
			writeValidationError(w, ve)
			return
		}
		h.log().Error("list products failed", "err", err)
		httpx.InternalError(w, r)
		return
	}
	httpx.WriteList(w, http.StatusOK, result.Items, result.Meta)
}

// GetProduct implements openapi.ServerInterface (GET /products/{productId}).
func (h *Handlers) GetProduct(w http.ResponseWriter, r *http.Request, productId openapi.ProductIdOrSlug) {
	product, err := h.Service.GetProduct(r.Context(), productId)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			httpx.WriteError(w, http.StatusNotFound, httpx.ErrCodeNotFound, "product not found")
			return
		}
		h.log().Error("get product failed", "err", err)
		httpx.InternalError(w, r)
		return
	}
	httpx.WriteData(w, http.StatusOK, product)
}

var _ openapi.ServerInterface = (*Handlers)(nil)
