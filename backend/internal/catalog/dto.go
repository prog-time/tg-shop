package catalog

import (
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

// categoryToWire converts a CategoryRecord to the generated openapi.Category
// type. Description/Image are always nil — see CategoryRecord's doc comment.
func categoryToWire(c CategoryRecord) openapi.Category {
	return openapi.Category{
		Id:        c.ID,
		ParentId:  c.ParentID,
		Name:      c.Name,
		Slug:      c.Slug,
		Position:  c.Position,
		IsActive:  c.IsActive,
		CreatedAt: c.CreatedAt,
		UpdatedAt: c.UpdatedAt,
	}
}

// productImageToWire converts a ProductImageRecord to openapi.ProductImage.
func productImageToWire(pi ProductImageRecord, publicMediaBaseURL string) openapi.ProductImage {
	return openapi.ProductImage{
		Media:    MediaToWire(pi.Media, publicMediaBaseURL),
		Position: pi.Position,
		Alt:      pi.Alt,
	}
}

// productListItemToWire converts a ProductListRecord (+ its resolved
// primary image, batch-fetched separately by Service) to
// openapi.ProductListItem.
func productListItemToWire(p ProductListRecord, publicMediaBaseURL string) openapi.ProductListItem {
	item := openapi.ProductListItem{
		Id:         p.ID,
		CategoryId: p.CategoryID,
		Name:       p.Name,
		Slug:       p.Slug,
		Price:      p.Price,
		InStock:    p.Stock > 0,
	}
	if p.PrimaryImage != nil {
		wire := MediaToWire(*p.PrimaryImage, publicMediaBaseURL)
		item.PrimaryImage = &wire
	}
	return item
}

// facetToWire converts a FacetRecord to openapi.Facet.
func facetToWire(f FacetRecord) openapi.Facet {
	values := make([]openapi.FacetValue, 0, len(f.Values))
	for _, v := range f.Values {
		values = append(values, openapi.FacetValue{
			DictionaryValueId: v.DictionaryValueID,
			Value:             v.Value,
			Count:             v.Count,
		})
	}
	return openapi.Facet{
		FieldDefinitionId: f.FieldDefinitionID,
		Code:              f.Code,
		Label:             f.Label,
		Type:              openapi.FieldDefinitionType(f.Type),
		Values:            values,
	}
}

// productToWire converts a ProductRecord to openapi.Product, resolving
// Attributes against fieldDefs (every field_definitions row for the
// product's category — including deprecated ones) and dictByID (every
// dictionary_values row referenced by a dictionary/dictionary_multi
// attribute, including archived ones — see
// Repo.ListDictionaryValuesByIDs's doc comment for why both of those
// "include the stale ones" choices matter here).
//
// products.attributes is stored keyed by field_definition_id (as a decimal
// string, since JSON object keys are always strings): a scalar JSON value
// for string/number/bool/date fields, or a JSON array of dictionary_value_id
// integers for dictionary/dictionary_multi fields (0..n elements — 0 or 1
// for a plain "dictionary" field, 0..n for "dictionary_multi"). This shape
// mirrors the write-side AttributeValueInput contract
// (field_definition_id + either value or dictionary_value_ids) field for
// field. There is no admin/write path yet (issue: catalog/product write is
// a separate, not-yet-started task) to have established this shape in code
// before now, so it is this package's judgment call for the read side —
// the future write path must produce exactly this shape, or this function
// (and its ..._test.go coverage) needs to move with it.
func productToWire(p ProductRecord, fieldDefs []FieldDefinitionRecord, dictByID map[int64]DictionaryValueRecord, publicMediaBaseURL string) (openapi.Product, error) {
	images := make([]openapi.ProductImage, 0, len(p.Images))
	for _, img := range p.Images {
		images = append(images, productImageToWire(img, publicMediaBaseURL))
	}

	attributes := make([]openapi.AttributeValue, 0, len(p.Attributes))
	for _, fd := range fieldDefs {
		raw, ok := p.Attributes[strconv.FormatInt(fd.ID, 10)]
		if !ok {
			continue
		}
		av, err := attributeValueToWire(fd, raw, dictByID)
		if err != nil {
			return openapi.Product{}, fmt.Errorf("resolve attribute (field_definition_id=%d): %w", fd.ID, err)
		}
		attributes = append(attributes, av)
	}

	return openapi.Product{
		Id:         p.ID,
		CategoryId: p.CategoryID,
		Name:       p.Name,
		Slug:       p.Slug,
		Price:      p.Price,
		Stock:      p.Stock,
		IsActive:   p.IsActive,
		Images:     images,
		Attributes: attributes,
		CreatedAt:  p.CreatedAt,
		UpdatedAt:  p.UpdatedAt,
	}, nil
}

func attributeValueToWire(fd FieldDefinitionRecord, raw json.RawMessage, dictByID map[int64]DictionaryValueRecord) (openapi.AttributeValue, error) {
	av := openapi.AttributeValue{
		FieldDefinitionId: fd.ID,
		Code:              fd.Code,
		Label:             fd.Label,
		Type:              openapi.FieldDefinitionType(fd.Type),
	}

	switch fd.Type {
	case string(openapi.FieldDefinitionTypeDictionary), string(openapi.FieldDefinitionTypeDictionaryMulti):
		var ids []int64
		if err := json.Unmarshal(raw, &ids); err != nil {
			return openapi.AttributeValue{}, fmt.Errorf("decode dictionary_value_ids: %w", err)
		}
		refs := make([]openapi.DictionaryValueRef, 0, len(ids))
		for _, id := range ids {
			dv, ok := dictByID[id]
			if !ok {
				// A dictionary_value_id referenced by attributes no longer
				// exists at all (not just archived). Values are archived,
				// never deleted (ADR-002), so this should be unreachable in
				// practice; skip rather than fail the whole product page.
				continue
			}
			refs = append(refs, openapi.DictionaryValueRef{
				Id:         dv.ID,
				Value:      dv.Value,
				IsArchived: dv.IsArchived,
			})
		}
		av.DictionaryValues = &refs

	case string(openapi.FieldDefinitionTypeNumber):
		var n float64
		if err := json.Unmarshal(raw, &n); err != nil {
			return openapi.AttributeValue{}, fmt.Errorf("decode number value: %w", err)
		}
		var uv openapi.AttributeValue_Value
		if err := uv.FromAttributeValueValue1(float32(n)); err != nil {
			return openapi.AttributeValue{}, err
		}
		av.Value = &uv

	case string(openapi.FieldDefinitionTypeBool):
		var b bool
		if err := json.Unmarshal(raw, &b); err != nil {
			return openapi.AttributeValue{}, fmt.Errorf("decode bool value: %w", err)
		}
		var uv openapi.AttributeValue_Value
		if err := uv.FromAttributeValueValue2(b); err != nil {
			return openapi.AttributeValue{}, err
		}
		av.Value = &uv

	default: // "string", "date" (and any future scalar type — same encoding)
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return openapi.AttributeValue{}, fmt.Errorf("decode string value: %w", err)
		}
		var uv openapi.AttributeValue_Value
		if err := uv.FromAttributeValueValue0(s); err != nil {
			return openapi.AttributeValue{}, err
		}
		av.Value = &uv
	}

	return av, nil
}
