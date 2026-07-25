package content

import (
	"github.com/prog-time/tg-shop/backend/internal/catalog"
	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

// postToWire converts a PostRecord to the generated openapi.Post type.
// BodyHtml is a naming judgment call (docs/database.md/migration 00005 name
// the column simply `body`) documenting that it is sanitized HTML from the
// admin's rich-text editor — see openapi.Post.BodyHtml's doc comment.
func postToWire(p PostRecord, publicMediaBaseURL string) openapi.Post {
	wire := openapi.Post{
		Id:          p.ID,
		Title:       p.Title,
		Slug:        p.Slug,
		BodyHtml:    p.Body,
		PublishedAt: p.PublishedAt,
		CreatedAt:   p.CreatedAt,
		UpdatedAt:   p.UpdatedAt,
	}
	if p.CoverImage != nil {
		media := catalog.MediaToWire(*p.CoverImage, publicMediaBaseURL)
		wire.CoverImage = &media
	}
	return wire
}
