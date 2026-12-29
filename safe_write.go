package dbh

import (
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// SafeWriteValue is the result of TableMeta.GetSafeWriteValue.
// Value is the cleaned and converted value, ready to pass to the driver.
// The other fields report what happened during the transformation.
type SafeWriteValue struct {
	Value      any
	Truncated  bool
	Converted  bool
	OutOfRange bool
	MaxSize    int
}

// GetSafeWriteValue applies the write transforms of the field to val and
// returns the result. It returns an error if the field does not exist on this
// table, or if a transform fails (e.g. an invalid date on a field without
// invalid_to_null).
func (t TableMeta) GetSafeWriteValue(name string, val any) (SafeWriteValue, error) {
	f := t.FieldByName(name)
	if f == nil {
		return SafeWriteValue{}, fmt.Errorf("unknown field: %s.%s", t.Table, name)
	}
	r := SafeWriteValue{Value: val, MaxSize: f.MaxSize}

	switch f.Type {
	case TypeVarchar, TypeChar, TypeText, TypeDate, TypeTimestamp, TypeJSON:
		s := toString(val)

		// Trim
		switch f.Trim {
		case TrimBoth:
			s = strings.TrimSpace(s)
		case TrimLeft:
			s = strings.TrimLeft(s, " \t\r\n")
		case TrimRight:
			s = strings.TrimRight(s, " \t\r\n")
		}

		// Case
		switch f.Case {
		case CaseLower:
			s = strings.ToLower(s)
		case CaseUpper:
			s = strings.ToUpper(s)
		}

		// Overflow (only meaningful for varchar and char)
		if (f.Type == TypeVarchar || f.Type == TypeChar) && f.MaxSize > 0 {
			runes := []rune(s)
			if len(runes) > f.MaxSize {
				switch f.Overflow {
				case OverflowTruncate:
					s = string(runes[:f.MaxSize])
					r.Truncated = true
				case OverflowError:
					return r, fmt.Errorf("%s.%s exceeds max size %d", t.Table, name, f.MaxSize)
				}
			}
		}

		// Validations
		if f.ValidateJSON && s != "" {
			if !json.Valid([]byte(s)) {
				if f.InvalidToNull {
					r.Value = nil
					return r, nil
				}
				return r, fmt.Errorf("%s.%s: invalid JSON", t.Table, name)
			}
		}
		if f.ValidateDate && s != "" {
			if _, err := time.Parse("2006-01-02", s); err != nil {
				if f.InvalidToNull {
					r.Value = nil
					return r, nil
				}
				return r, fmt.Errorf("%s.%s: invalid date (want YYYY-MM-DD): %w", t.Table, name, err)
			}
		}
		if f.ValidateTime && s != "" {
			if _, err := time.Parse(time.RFC3339, s); err != nil {
				if f.InvalidToNull {
					r.Value = nil
					return r, nil
				}
				return r, fmt.Errorf("%s.%s: invalid timestamp (want RFC3339): %w", t.Table, name, err)
			}
		}

		// zero_to_null on a string: empty becomes NULL
		if f.ZeroToNull && s == "" {
			r.Value = nil
			return r, nil
		}
		r.Value = s

	case TypeDecimal:
		// Written as text: the driver would turn a float into something the
		// database has to round again.
		n, err := parseDecimal(val)
		if err != nil {
			return r, fmt.Errorf("%s.%s: %w", t.Table, name, err)
		}
		s := fixedDecimal(n, f.Decimals)
		if whole, _, _ := strings.Cut(strings.TrimPrefix(s, "-"), "."); f.MaxSize > 0 &&
			whole != "0" && len(whole) > f.MaxSize-f.Decimals {
			r.OutOfRange = true
			return r, fmt.Errorf("%s.%s: %s does not fit in decimal(%d,%d)", t.Table, name, s, f.MaxSize, f.Decimals)
		}
		_, isText := val.(string)
		r.Converted = !isText

		// zero_to_null on a decimal: 0 becomes NULL
		if f.ZeroToNull && strings.Trim(s, "0.") == "" {
			r.Value = nil
			return r, nil
		}
		r.Value = s

	case TypeBigInt, TypeInt, TypeTinyInt:
		// Handle bool input on tinyint columns.
		if f.Type == TypeTinyInt {
			if b, ok := val.(bool); ok {
				r.Converted = true
				if f.ZeroToNull && !b {
					r.Value = nil
					return r, nil
				}
				if b {
					r.Value = int64(1)
				} else {
					r.Value = int64(0)
				}
				return r, nil
			}
		}

		n, conv, err := toInt64(val)
		if err != nil {
			return r, fmt.Errorf("%s.%s: %w", t.Table, name, err)
		}
		r.Converted = conv

		// Range check for int (32-bit)
		if f.Type == TypeInt {
			i := int(n)
			if int64(i) != n {
				r.OutOfRange = true
			}
		}

		// zero_to_null on a numeric: 0 becomes NULL
		if f.ZeroToNull && n == 0 {
			r.Value = nil
			return r, nil
		}
		r.Value = n
	}

	return r, nil
}

// --- helpers -----------------------------------------------------------------

func toString(val any) string {
	switch v := val.(type) {
	case string:
		return v
	case nil:
		return ""
	default:
		return fmt.Sprintf("%v", v)
	}
}

var decimalSyntax = regexp.MustCompile(`^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d{1,3})?$`)

// parseDecimal reads a number, or a text holding one, without losing digits.
// nil and the empty string are 0, as in toInt64.
func parseDecimal(val any) (*big.Rat, error) {
	var s string
	switch v := val.(type) {
	case nil:
	case string:
		s = strings.TrimSpace(v)
	case []byte:
		s = strings.TrimSpace(string(v))
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		s = fmt.Sprint(v)
	case float32:
		s = strconv.FormatFloat(float64(v), 'g', -1, 32)
	case float64:
		// The shortest text that is this number: 1.005, not 1.00499999999999989...
		s = strconv.FormatFloat(v, 'g', -1, 64)
	default:
		return nil, fmt.Errorf("unsupported type %T for decimal conversion", val)
	}
	if s == "" {
		return new(big.Rat), nil
	}
	if decimalSyntax.MatchString(s) {
		if n, ok := new(big.Rat).SetString(s); ok {
			return n, nil
		}
	}
	return nil, fmt.Errorf("cannot parse %q as a decimal", s)
}

// fixedDecimal writes n with exactly the given decimals, halves rounded away
// from zero as MySQL does, never in exponential form.
func fixedDecimal(n *big.Rat, decimals int) string {
	s := n.FloatString(decimals)
	if strings.Trim(s, "-0.") == "" {
		s = strings.TrimPrefix(s, "-") // no "-0.00"
	}
	return s
}

// decimalText is the text of a decimal column as read from the database. MySQL
// returns text already; SQLite returns a float or an integer. What is not a
// number is left as it is.
func decimalText(src any, decimals int) string {
	n, err := parseDecimal(src)
	if err != nil {
		return toText(src)
	}
	return fixedDecimal(n, decimals)
}

func pow10(n int) *big.Rat {
	return new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(n)), nil))
}

// scaledToColumn writes an integer that carries decimals inside as the number
// it stands for, with no more decimals than the column: 145678 is "14.56" in
// a decimal(10,2), or "14.57" if the column rounds.
func scaledToColumn(n int64, meta *TableMetaField) string {
	carried, decimals := meta.GoDecimals, min(meta.GoDecimals, meta.Decimals)
	if !meta.Round {
		for ; carried > decimals; carried-- {
			n /= 10
		}
	}
	return fixedDecimal(new(big.Rat).Quo(new(big.Rat).SetInt64(n), pow10(carried)), decimals)
}

// scaledFromDecimal is the opposite: "14.50" with 4 is 145000. Decimals beyond
// those are cut; a number too big for the integer is an error.
func scaledFromDecimal(src any, decimals int) (int64, error) {
	n, err := parseDecimal(src)
	if err != nil {
		return 0, err
	}
	n = new(big.Rat).Mul(n, pow10(decimals))
	whole := new(big.Int).Quo(n.Num(), n.Denom())
	if !whole.IsInt64() {
		return 0, fmt.Errorf("%s is too big for its Go type", toText(src))
	}
	return whole.Int64(), nil
}

func toText(v any) string {
	if b, ok := v.([]byte); ok {
		return string(b)
	}
	return toString(v)
}

func toInt64(val any) (int64, bool, error) {
	switch v := val.(type) {
	case int64:
		return v, false, nil
	case int:
		return int64(v), false, nil
	case int32:
		return int64(v), true, nil
	case float64:
		return int64(v), true, nil
	case string:
		if v == "" {
			return 0, true, nil
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return 0, false, fmt.Errorf("cannot parse %q as int64: %w", v, err)
		}
		return n, true, nil
	case nil:
		return 0, true, nil
	default:
		return 0, false, fmt.Errorf("unsupported type %T for int64 conversion", val)
	}
}
