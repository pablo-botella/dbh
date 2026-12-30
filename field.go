package dbh

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"reflect"
	"time"
)

// Field is one column of a Record: its value plus what is known about it.
// T is the type the model struct gives the column, so a nullable column is a
// field of a type that can hold NULL (*int64, sql.NullString).
//
// The value changes only through Set and SetValue; that is how the record
// knows what to write.
type Field[T any] struct {
	value   T
	null    bool // the column holds NULL
	loaded  bool // the value came from the database, or was written to it
	changed bool // set since then

	orig     *T // the value before the first Set; nil when not changed
	origNull bool

	meta *TableMetaField
}

// AnyField is what every field of a record offers, whatever its type. Only
// Field and AutoField implement it.
type AnyField interface {
	// Name is the column name.
	Name() string
	// Meta describes the column.
	Meta() *TableMetaField
	// Value is Get without the static type.
	Value() any
	// OriginalValue is Original without the static type.
	OriginalValue() any
	// SetValue is Set for a value whose type is not known when compiling:
	// it converts, and fails when it cannot.
	SetValue(v any) error

	IsNull() bool
	IsLoaded() bool
	IsChanged() bool
	IsPrimaryKey() bool
	IsAutoIncrement() bool

	bind(meta *TableMetaField)
	scan(src any) error
	assign(v any)
	markSaved(stored any) error
	discard()
}

var (
	_ AnyField = (*Field[string])(nil)
	_ AnyField = (*AutoField[int64])(nil)
)

// Get returns the value. It is the zero value when the column was not
// loaded, and when it holds NULL and T has no way to say so.
func (f *Field[T]) Get() T { return f.value }

// Set gives the field a value and marks it as changed, even if the value is
// the one it had. The write tags of the column (trim, validate_date...) are
// applied when the record is saved.
func (f *Field[T]) Set(v T) {
	if !f.changed {
		old := f.value
		f.orig, f.origNull = &old, f.null
	}
	f.value = v
	f.null = isNil(v)
	f.changed = true
}

// Original returns the value before it was changed: what the database had
// when it was loaded or last saved. It equals Get on an unchanged field.
func (f *Field[T]) Original() T {
	if f.changed {
		return *f.orig
	}
	return f.value
}

// SetValue converts v to the type of the field and sets it. Text is parsed,
// so it takes values from a form. nil is an error unless T can hold NULL.
func (f *Field[T]) SetValue(v any) error {
	if t, ok := v.(T); ok {
		f.Set(t)
		return nil
	}
	var zero T
	if v == nil {
		if !isNil(zero) {
			return fmt.Errorf("%s: a %T cannot hold NULL", f.Name(), zero)
		}
		f.Set(zero)
		return nil
	}
	src, err := f.decimalSource(f.roundedSource(v))
	if err != nil {
		return fmt.Errorf("%s: %w", f.Name(), err)
	}
	t, err := decode[T](src, f.columnType())
	if err != nil {
		return fmt.Errorf("%s: %w", f.Name(), err)
	}
	f.Set(t)
	return nil
}

// Value returns the value as any.
func (f *Field[T]) Value() any { return f.value }

// OriginalValue returns the original value as any.
func (f *Field[T]) OriginalValue() any { return f.Original() }

// IsNull reports whether the column holds NULL. It tells a NULL from an empty
// value even when T cannot, as with a string.
func (f *Field[T]) IsNull() bool { return f.null }

// IsLoaded reports whether the value of the column in the database is known:
// it was asked for in the query, or it has been saved.
func (f *Field[T]) IsLoaded() bool { return f.loaded }

// IsChanged reports whether the field was set since it was loaded or saved.
func (f *Field[T]) IsChanged() bool { return f.changed }

// IsPrimaryKey reports whether the column is (part of) the primary key.
func (f *Field[T]) IsPrimaryKey() bool { return f.meta != nil && f.meta.IsPrimaryKey }

// IsAutoIncrement reports whether the database generates the value.
func (f *Field[T]) IsAutoIncrement() bool { return f.meta != nil && f.meta.AutoInc }

// Meta describes the column; nil if the record does not come from a recordset.
func (f *Field[T]) Meta() *TableMetaField { return f.meta }

// Name returns the column name.
func (f *Field[T]) Name() string {
	if f.meta == nil {
		return ""
	}
	return f.meta.Name
}

func (f *Field[T]) columnType() ColumnType {
	if f.meta == nil {
		return TypeUnknown
	}
	return f.meta.Type
}

// decimalSource prepares the value of a decimal column for the type the model
// gives it. Held as text it is "1234567.80", where database/sql would give
// "1.2345678e+06"; held as an integer with decimals inside, that integer.
func (f *Field[T]) decimalSource(src any) (any, error) {
	if f.columnType() != TypeDecimal {
		return src, nil
	}
	if f.meta.GoDecimals > 0 {
		switch src.(type) {
		case string, []byte, float32, float64, int, int32, int64:
			return scaledFromDecimal(src, f.meta.GoDecimals)
		}
		return src, nil
	}
	var zero T
	switch src.(type) {
	case float32, float64, int, int32, int64:
		if wantsText(zero) {
			return decimalText(src, f.meta.Decimals), nil
		}
	}
	return src, nil
}

// roundedSource rounds, straight to the decimals of the column, a number on
// its way to a type that would cut it, when the column says to round. What is
// not a number is left for decimalSource to refuse.
func (f *Field[T]) roundedSource(src any) any {
	if f.columnType() != TypeDecimal || !f.meta.Round || f.meta.GoDecimals == 0 {
		return src
	}
	switch src.(type) {
	case string, []byte, float32, float64:
		if n, err := parseDecimal(src); err == nil {
			return fixedDecimal(n, min(f.meta.Decimals, f.meta.GoDecimals))
		}
	}
	return src
}

func (f *Field[T]) bind(meta *TableMetaField) { f.meta = meta }

// scan takes a value read from the database.
func (f *Field[T]) scan(src any) error {
	var v T
	if src != nil {
		src, err := f.decimalSource(src)
		if err != nil {
			return fmt.Errorf("%s: %w", f.Name(), err)
		}
		if v, err = decode[T](src, f.columnType()); err != nil {
			return fmt.Errorf("%s: %w", f.Name(), err)
		}
	}
	*f = Field[T]{value: v, null: src == nil, loaded: true, meta: f.meta}
	return nil
}

// assign sets the value a model struct has for the column.
func (f *Field[T]) assign(v any) {
	t, _ := v.(T)
	f.Set(t)
}

// markSaved settles the field once stored, the value that reached the
// database. When the write tags changed the value (trim, truncate...), the
// field takes the one that was written.
func (f *Field[T]) markSaved(stored any) error {
	cut := f.meta != nil && f.meta.GoDecimals > f.meta.Decimals
	if plain, err := columnValue(f.value, f.meta); err != nil || plain != stored || cut {
		return f.scan(stored)
	}
	*f = Field[T]{value: f.value, null: stored == nil, loaded: true, meta: f.meta}
	return nil
}

func (f *Field[T]) discard() {
	if f.changed {
		f.value, f.null = *f.orig, f.origNull
		f.changed, f.orig = false, nil
	}
}

// AutoField is the field of an auto-increment column. The database gives it
// its value, so it has no Set.
type AutoField[T any] struct{ f Field[T] }

// Get returns the value; zero until the row is inserted.
func (a *AutoField[T]) Get() T { return a.f.Get() }

// Original equals Get: the field cannot be changed.
func (a *AutoField[T]) Original() T { return a.f.Get() }

// Value returns the value as any.
func (a *AutoField[T]) Value() any { return a.f.Value() }

// OriginalValue equals Value: the field cannot be changed.
func (a *AutoField[T]) OriginalValue() any { return a.f.Value() }

// SetValue always fails: the database gives the value.
func (a *AutoField[T]) SetValue(any) error {
	return fmt.Errorf("%s: an auto-increment column cannot be set", a.f.Name())
}

// IsNull reports whether the column holds NULL.
func (a *AutoField[T]) IsNull() bool { return a.f.IsNull() }

// IsLoaded reports whether the value is known.
func (a *AutoField[T]) IsLoaded() bool { return a.f.IsLoaded() }

// IsChanged is always false.
func (a *AutoField[T]) IsChanged() bool { return false }

// IsPrimaryKey reports whether the column is (part of) the primary key.
func (a *AutoField[T]) IsPrimaryKey() bool { return a.f.IsPrimaryKey() }

// IsAutoIncrement is true.
func (a *AutoField[T]) IsAutoIncrement() bool { return true }

// Meta describes the column.
func (a *AutoField[T]) Meta() *TableMetaField { return a.f.Meta() }

// Name returns the column name.
func (a *AutoField[T]) Name() string { return a.f.Name() }

func (a *AutoField[T]) bind(meta *TableMetaField)  { a.f.bind(meta) }
func (a *AutoField[T]) scan(src any) error         { return a.f.scan(src) }
func (a *AutoField[T]) assign(v any)               { a.f.value, _ = v.(T) }
func (a *AutoField[T]) markSaved(stored any) error { return a.f.scan(stored) }
func (a *AutoField[T]) discard()                   {}

// --- Conversions -------------------------------------------------------------

const (
	dateLayout     = "2006-01-02"
	dateTimeLayout = "2006-01-02 15:04:05.999999"
)

// decode converts a non-nil value to T with the rules of database/sql, and
// bridges dates: some drivers return them as time.Time and some as text, and
// the model may want either.
func decode[T any](src any, col ColumnType) (T, error) {
	var n sql.Null[T]
	switch v := src.(type) {
	case time.Time:
		if wantsText(n.V) {
			src = formatTime(v, col)
		}
	case string:
		if wantsTime(n.V) {
			t, err := parseTime(v)
			if err != nil {
				return n.V, err
			}
			src = t
		}
	case []byte:
		if wantsTime(n.V) {
			t, err := parseTime(string(v))
			if err != nil {
				return n.V, err
			}
			src = t
		}
	}
	err := n.Scan(src)
	return n.V, err
}

func wantsText(zero any) bool {
	if _, ok := zero.(sql.NullString); ok {
		return true
	}
	t := reflect.TypeOf(zero)
	return t != nil && (t.Kind() == reflect.String ||
		t.Kind() == reflect.Pointer && t.Elem().Kind() == reflect.String)
}

func wantsTime(zero any) bool {
	switch zero.(type) {
	case time.Time, *time.Time, sql.NullTime:
		return true
	}
	return false
}

func formatTime(t time.Time, col ColumnType) string {
	if col == TypeDate {
		return t.Format(dateLayout)
	}
	return t.Format(dateTimeLayout)
}

func parseTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	for _, layout := range []string{dateTimeLayout, dateLayout, time.RFC3339Nano} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("cannot read %q as a date", s)
}

// isNil reports whether a value stands for NULL: a nil pointer or slice, or
// an invalid sql.Null*.
func isNil(v any) bool {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Invalid:
		return true
	case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface:
		if rv.IsNil() {
			return true
		}
	}
	if val, ok := v.(driver.Valuer); ok {
		dv, err := val.Value()
		return err == nil && dv == nil
	}
	return false
}

// columnValue is plainValue for a column: an integer that carries decimals
// inside becomes the number it stands for, cut to the decimals of the column,
// or rounded if the column says so. Cutting is what those types do when they
// are shown, so what is stored is what was seen.
func columnValue(v any, meta *TableMetaField) (any, error) {
	if meta == nil {
		return plainValue(v, TypeUnknown)
	}
	plain, err := plainValue(v, meta.Type)
	if n, ok := plain.(int64); ok && meta.Type == TypeDecimal && meta.GoDecimals > 0 {
		return scaledToColumn(n, meta), nil
	}
	return plain, err
}

// plainValue reduces the value of a field to nil, a string or a number: the
// input GetSafeWriteValue understands.
func plainValue(v any, col ColumnType) (any, error) {
	if isNil(v) {
		return nil, nil
	}
	if val, ok := v.(driver.Valuer); ok {
		dv, err := val.Value()
		if err != nil {
			return nil, err
		}
		v = dv
	}
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil, nil
		}
		rv = rv.Elem()
	}
	if t, ok := rv.Interface().(time.Time); ok {
		return formatTime(t, col), nil
	}
	if rv.Kind() == reflect.Slice && rv.Type().Elem().Kind() == reflect.Uint8 {
		return string(rv.Bytes()), nil
	}
	return normalizeReflectValue(rv), nil
}

// normalizeReflectValue converts a reflect.Value to a native Go scalar, so
// the type switches in toInt64 and toString recognise it (a named integer
// type becomes int64, for instance).
func normalizeReflectValue(fv reflect.Value) any {
	switch fv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return fv.Int()
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return int64(fv.Uint())
	case reflect.String:
		return fv.String()
	case reflect.Bool:
		return fv.Bool()
	case reflect.Float32, reflect.Float64:
		return fv.Float()
	default:
		return fv.Interface()
	}
}
