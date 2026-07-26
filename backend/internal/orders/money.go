package orders

import (
	"fmt"
	"strconv"
	"strings"
)

// moneyToCents and centsToMoney mirror cart.moneyToCents/centsToMoney
// exactly (see that file's doc comment for the rationale: integer-cents
// arithmetic so subtotal/total arithmetic never touches floating point).
// Duplicated here rather than shared — see internal/delivery/money.go's
// identical doc comment for why no package yet owns this centrally.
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
