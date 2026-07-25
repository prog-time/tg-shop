package cart

import (
	"fmt"
	"strconv"
	"strings"
)

// moneyToCents parses a Money-formatted decimal string ("N.NN", guaranteed
// by products.price's NUMERIC(12,2)::text cast — see repo.go) into integer
// cents, so line-total/subtotal arithmetic never touches floating point
// (adding many float64 prices could otherwise drift a cent off by
// accumulated rounding error).
func moneyToCents(s string) (int64, error) {
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	parts := strings.SplitN(s, ".", 2)
	whole, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse money %q: %w", s, err)
	}
	var frac int64
	if len(parts) == 2 {
		fracStr := parts[1]
		for len(fracStr) < 2 {
			fracStr += "0"
		}
		fracStr = fracStr[:2]
		frac, err = strconv.ParseInt(fracStr, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("parse money %q: %w", s, err)
		}
	}
	cents := whole*100 + frac
	if neg {
		cents = -cents
	}
	return cents, nil
}

// centsToMoney formats integer cents back into the Money wire format
// ("N.NN"), the inverse of moneyToCents.
func centsToMoney(cents int64) string {
	neg := cents < 0
	if neg {
		cents = -cents
	}
	s := fmt.Sprintf("%d.%02d", cents/100, cents%100)
	if neg {
		s = "-" + s
	}
	return s
}
