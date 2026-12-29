package dbh

import (
	"database/sql"
	"math"
	"strings"
	"testing"
)

func decimalMeta() TableMeta {
	return TableMeta{Table: "t", Fields: []TableMetaField{
		{Name: "price", Type: TypeDecimal, MaxSize: 10, Decimals: 2},
		{Name: "fee", Type: TypeDecimal, MaxSize: 10, Decimals: 2, ZeroToNull: true},
		{Name: "rate", Type: TypeDecimal, MaxSize: 2, Decimals: 2},
		{Name: "country", Type: TypeChar, MaxSize: 2, Case: CaseUpper, Overflow: OverflowError},
	}}
}

func TestDecimalWrite(t *testing.T) {
	for _, c := range []struct {
		field string
		in    any
		want  any
	}{
		{"price", 1234567.89, "1234567.89"}, // %v gives 1.23456789e+06
		{"price", 1e6, "1000000.00"},
		{"price", 1.005, "1.01"},
		{"price", -1.005, "-1.01"},
		{"price", -0.001, "0.00"},
		{"price", float32(0.1), "0.10"},
		{"price", int64(7), "7.00"},
		{"price", " 12.5 ", "12.50"},
		{"price", "1.5e3", "1500.00"},
		{"price", "", "0.00"},
		{"price", "99999999.99", "99999999.99"},
		{"fee", 0.0, nil},
		{"fee", "0.00", nil},
		{"fee", 0.001, nil},
		{"fee", 100.0, "100.00"},
		{"rate", 0.25, "0.25"},
		{"country", "es", "ES"},
	} {
		sw, err := decimalMeta().GetSafeWriteValue(c.field, c.in)
		if err != nil || sw.Value != c.want {
			t.Errorf("%s = %v: got %v, %v; want %v", c.field, c.in, sw.Value, err, c.want)
		}
	}
	for _, c := range []struct {
		field string
		in    any
		want  string
	}{
		{"price", 100000000.0, "does not fit"},
		{"price", "99999999.995", "does not fit"}, // it rounds up to one digit more
		{"rate", 1.0, "does not fit"},
		{"price", "12,50", "cannot parse"},
		{"price", "1/3", "cannot parse"},
		{"price", "0x10", "cannot parse"},
		{"price", math.NaN(), "cannot parse"},
		{"price", math.Inf(1), "cannot parse"},
		{"price", true, "unsupported type"},
		{"country", "ESP", "exceeds max size"},
	} {
		if _, err := decimalMeta().GetSafeWriteValue(c.field, c.in); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s = %v: want an error with %q, got %v", c.field, c.in, c.want, err)
		}
	}
}

// Drivers return a decimal as text (MySQL) or as a number (SQLite).
func TestDecimalRead(t *testing.T) {
	meta := decimalMeta().Fields[0]
	for _, src := range []any{[]byte("1234567.80"), "1234567.80", 1234567.8} {
		var text Field[string]
		var null Field[sql.NullString]
		var num Field[float64]
		for _, f := range []AnyField{&text, &null, &num} {
			f.bind(&meta)
			if err := f.scan(src); err != nil {
				t.Fatalf("%T: %v", src, err)
			}
		}
		if text.Get() != "1234567.80" || null.Get().String != "1234567.80" || num.Get() != 1234567.8 {
			t.Errorf("%T: got %q, %q, %v", src, text.Get(), null.Get().String, num.Get())
		}
		if got := decimalText(src, 2); got != "1234567.80" {
			t.Errorf("decimalText(%T) = %q", src, got)
		}
	}
}

func TestDecimalAndCharDDL(t *testing.T) {
	m := decimalMeta()
	for i, want := range map[int][2]string{0: {"DECIMAL(10,2)", "NUMERIC"}, 3: {"CHAR(2)", "TEXT"}} {
		if my, lite := m.Fields[i].TypeDDL(MySQL), m.Fields[i].TypeDDL(SQLite); my != want[0] || lite != want[1] {
			t.Errorf("%s: got %q and %q, want %v", m.Fields[i].Name, my, lite, want)
		}
	}
}

// money is an integer with four decimals inside, as fixed64.Money64.
type money int64

func TestDecimalInScaledInteger(t *testing.T) {
	meta := TableMetaField{Name: "price", Type: TypeDecimal, MaxSize: 10, Decimals: 2, GoDecimals: 4}
	var f Field[money]
	var p Field[*money]
	f.bind(&meta)
	p.bind(&meta)
	for _, c := range []struct {
		src  any
		want money
	}{
		{[]byte("14.50"), 145000}, {"-0.05", -500}, {14.5, 145000}, {int64(10), 100000}, {"0.1234", 1234},
		{"1.23456", 12345}, {"-1.23456", -12345}, // cut, as ParseMoney64
	} {
		if err := f.scan(c.src); err != nil || f.Get() != c.want {
			t.Errorf("scan(%v) = %d, %v; want %d", c.src, f.Get(), err, c.want)
		}
		if err := p.SetValue(c.src); err != nil || *p.Get() != c.want {
			t.Errorf("SetValue(%v): %v", c.src, err)
		}
	}
	for src, want := range map[any]string{"922337203685478": "too big", "abc": "cannot parse"} {
		if err := f.scan(src); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("scan(%v): want an error with %q, got %v", src, want, err)
		}
	}
	if err := p.scan(nil); err != nil || p.Get() != nil {
		t.Errorf("NULL: %v, %v", p.Get(), err)
	}
	for in, want := range map[money]string{145000: "14.50", 145678: "14.56", -145678: "-14.56", -99: "0.00", 0: "0.00"} {
		if got, err := columnValue(in, &meta); err != nil || got != want {
			t.Errorf("columnValue(%d) = %v, %v; want %s", in, got, err, want)
		}
	}
	// Saved with fewer decimals than it carries: the field takes what was written.
	f.Set(145678)
	if err := f.markSaved("14.56"); err != nil || f.Get() != 145600 {
		t.Errorf("after saving: %d, %v", f.Get(), err)
	}
}

func TestDecimalRound(t *testing.T) {
	meta := TableMetaField{Name: "price", Type: TypeDecimal, MaxSize: 10, Decimals: 2, GoDecimals: 4, Round: true}
	var f Field[money]
	f.bind(&meta)
	for in, want := range map[money]string{145678: "14.57", 145649: "14.56", 1250: "0.13", -1250: "-0.13", -49: "0.00", 145000: "14.50"} {
		if got, err := columnValue(in, &meta); err != nil || got != want {
			t.Errorf("columnValue(%d) = %v, %v; want %s", in, got, err, want)
		}
	}
	for src, want := range map[any]money{
		"14.58678": 145900, 14.58678: 145900, "14.50": 145000, int64(14): 140000,
		"14.544996": 145400, // rounded once: through 14.5450 it would be 14.55
	} {
		if err := f.SetValue(src); err != nil || f.Get() != want {
			t.Errorf("SetValue(%v) = %d, %v; want %d", src, f.Get(), err, want)
		}
	}
	if err := f.SetValue("abc"); err == nil {
		t.Error("SetValue(abc) should fail")
	}
}
