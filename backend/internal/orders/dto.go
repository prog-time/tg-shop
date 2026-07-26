package orders

import (
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

// OrderNumber derives the contract's human-friendly display string
// (docs/api/openapi.yaml Order.number: "derived, human-friendly display
// string (e.g. `ORD-000123`), not a separate stored column") from an order
// id. orderToWire (below) and the outbox event payload's order_number field
// (service.go's CreateOrder) MUST both compute this the same way — the two
// are read by different consumers (the storefront client vs. the
// notifications consumer in the worker/outbox-relay half of issue #8) and
// must never drift apart, hence one exported function used by both.
func OrderNumber(id int64) string {
	return fmt.Sprintf("ORD-%06d", id)
}

// orderToWire converts an OrderRecord (plus its already-decoded items) to
// the generated openapi.Order type. Subtotal is derived by re-summing each
// item's LineTotal (itself price*quantity) rather than trusting a stored
// column — docs/api/openapi.yaml documents Subtotal as "derived... not a
// separate stored column", matching Total, which IS stored (orders.total).
func orderToWire(rec OrderRecord) (*openapi.Order, error) {
	items := make([]openapi.OrderItem, 0, len(rec.Items))
	var subtotalCents int64
	for _, it := range rec.Items {
		priceCents, err := moneyToCents(it.Price)
		if err != nil {
			return nil, fmt.Errorf("parse item price: %w", err)
		}
		lineCents := priceCents * int64(it.Quantity)
		subtotalCents += lineCents

		attrs := it.Attributes
		if attrs == nil {
			attrs = []openapi.AttributeSnapshot{}
		}
		items = append(items, openapi.OrderItem{
			Id:         it.ID,
			ProductId:  it.ProductID,
			Name:       it.Name,
			Price:      it.Price,
			Quantity:   it.Quantity,
			Attributes: attrs,
			LineTotal:  centsToMoney(lineCents),
		})
	}

	return &openapi.Order{
		Id:                rec.ID,
		Number:            OrderNumber(rec.ID),
		CustomerId:        rec.UserID,
		Status:            openapi.OrderStatus(rec.Status),
		Items:             items,
		DeliveryMethodId:  rec.DeliveryMethodID,
		DeliveryName:      rec.DeliveryNameSnapshot,
		DeliveryPrice:     rec.DeliveryPriceSnapshot,
		Address:           rec.Address.Address,
		PaymentMethodId:   rec.PaymentMethodID,
		PaymentMethodName: rec.PaymentNameSnapshot,
		// Payment stays nil: initiating/tracking payment is the Payment
		// Module's job (#9, not started) — see this package's doc comment.
		Payment:   nil,
		Subtotal:  centsToMoney(subtotalCents),
		Total:     rec.Total,
		Comment:   rec.Address.OrderComment,
		CreatedAt: rec.CreatedAt,
		UpdatedAt: rec.UpdatedAt,
	}, nil
}

// buildAttributeSnapshots resolves a purchased line's raw products.attributes
// (keyed by field_definition_id, see ProductLockRecord's doc comment)
// against fieldDefs (every field_definitions row for the line's category)
// and dictByID (every dictionary_values row referenced by a dictionary/
// dictionary_multi attribute among the lines being checked out), freezing
// each into plain display text — never a dictionary-value id — per the
// order_items invariant (docs/architecture.md: a later rename or archival
// must never alter what a past order shows).
//
// This mirrors catalog.attributeValueToWire's type-switch/decode structure
// closely, but produces AttributeSnapshot's frozen-text shape instead of
// AttributeValue's id-carrying one — a genuinely different wire shape for a
// genuinely different purpose (see this package's doc comment on repo.go for
// why that makes it a deliberate copy, not a shared function).
func buildAttributeSnapshots(attrs map[string]json.RawMessage, fieldDefs []FieldDefinitionRecord, dictByID map[int64]DictionaryValueRecord) ([]openapi.AttributeSnapshot, error) {
	out := make([]openapi.AttributeSnapshot, 0, len(fieldDefs))
	for _, fd := range fieldDefs {
		raw, ok := attrs[strconv.FormatInt(fd.ID, 10)]
		if !ok {
			continue
		}

		snap := openapi.AttributeSnapshot{Code: fd.Code, Label: fd.Label}
		switch fd.Type {
		case string(openapi.FieldDefinitionTypeDictionary), string(openapi.FieldDefinitionTypeDictionaryMulti):
			var ids []int64
			if err := json.Unmarshal(raw, &ids); err != nil {
				return nil, fmt.Errorf("decode dictionary_value_ids (field_definition_id=%d): %w", fd.ID, err)
			}
			labels := make([]string, 0, len(ids))
			for _, id := range ids {
				if dv, ok := dictByID[id]; ok {
					labels = append(labels, dv.Value)
				}
				// A referenced dictionary_value_id that no longer exists at
				// all (not just archived) is skipped — should be
				// unreachable in practice (values are archived, never
				// deleted, ADR-002), same reasoning as
				// catalog.attributeValueToWire's identical skip.
			}
			if len(labels) == 0 {
				continue
			}
			if fd.Type == string(openapi.FieldDefinitionTypeDictionary) {
				if err := snap.Value.FromAttributeSnapshotValue0(labels[0]); err != nil {
					return nil, err
				}
			} else {
				if err := snap.Value.FromAttributeSnapshotValue1(labels); err != nil {
					return nil, err
				}
			}

		case string(openapi.FieldDefinitionTypeNumber):
			var n float64
			if err := json.Unmarshal(raw, &n); err != nil {
				return nil, fmt.Errorf("decode number value (field_definition_id=%d): %w", fd.ID, err)
			}
			if err := snap.Value.FromAttributeSnapshotValue0(strconv.FormatFloat(n, 'f', -1, 64)); err != nil {
				return nil, err
			}

		case string(openapi.FieldDefinitionTypeBool):
			var b bool
			if err := json.Unmarshal(raw, &b); err != nil {
				return nil, fmt.Errorf("decode bool value (field_definition_id=%d): %w", fd.ID, err)
			}
			if err := snap.Value.FromAttributeSnapshotValue0(strconv.FormatBool(b)); err != nil {
				return nil, err
			}

		default: // "string", "date" and any future scalar type — same encoding.
			var v string
			if err := json.Unmarshal(raw, &v); err != nil {
				return nil, fmt.Errorf("decode string value (field_definition_id=%d): %w", fd.ID, err)
			}
			if err := snap.Value.FromAttributeSnapshotValue0(v); err != nil {
				return nil, err
			}
		}

		out = append(out, snap)
	}
	return out, nil
}
