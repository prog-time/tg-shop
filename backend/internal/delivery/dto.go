package delivery

import (
	"encoding/json"

	"github.com/prog-time/tg-shop/backend/internal/openapi"
)

// methodToWire converts a MethodRecord to the generated openapi.DeliveryMethod
// type. Config is decoded to a generic map only for the wire response — the
// business logic (computeCost) reads the raw JSON directly (see service.go)
// so a malformed config never breaks the wire conversion either.
func methodToWire(m MethodRecord) openapi.DeliveryMethod {
	dm := openapi.DeliveryMethod{
		Id:       m.ID,
		Code:     m.Code,
		Name:     m.Name,
		Price:    m.Price,
		IsActive: m.IsActive,
	}
	if len(m.Config) > 0 {
		var cfg map[string]interface{}
		if err := json.Unmarshal(m.Config, &cfg); err == nil {
			dm.Config = &cfg
		}
	}
	return dm
}
