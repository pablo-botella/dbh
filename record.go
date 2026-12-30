package dbh

import (
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// Record is one row of a table, able to save itself. It is embedded in the
// Rec<Struct> types that the dbh-table-meta generator writes, which add one
// field per column:
//
//	r.Name.Set("Ann")
//	err := r.Save(db) // UPDATE users SET name = ? WHERE id = ?
//
// Nothing reaches the database until Save. A record holds pointers to its own
// fields: use it through its pointer, never copy it.
type Record struct {
	meta   *TableMeta
	fields []AnyField

	isNew   bool // not in the database yet
	deleted bool // marked to be deleted
	gone    bool // deleted from the database, or discarded before reaching it
	stale   bool // saved without refresh

	// scope is the column list of the recordset the record was added to: what
	// an INSERT writes, and what is taken from a struct. nil means every
	// column. A field changed with Set is written even if it is not in it.
	scope []string
}

// RecordModel is implemented by the generated record types. Application code
// does not call it.
type RecordModel interface {
	Dbh_record_meta() TableMeta
	// Dbh_record_bind returns the embedded record and its fields, in the
	// order of the metadata.
	Dbh_record_bind() (*Record, []AnyField)
}

// newRecord returns an empty record, ready to be filled in and inserted. The
// recordset it is added to says which columns it works with.
func newRecord[R any]() *R {
	meta := modelOf(new(R)).Dbh_record_meta()
	r, rec := bindRecord[R](&meta)
	rec.isNew = true
	return r
}

func modelOf(r any) RecordModel {
	m, ok := r.(RecordModel)
	if !ok {
		panic(fmt.Sprintf("dbh: %T is not a generated record type", r))
	}
	return m
}

// bindRecord creates an R and connects its fields to their columns.
func bindRecord[R any](meta *TableMeta) (*R, *Record) {
	r := new(R)
	rec, fields := modelOf(r).Dbh_record_bind()
	i := 0
	for j := range meta.Fields {
		if meta.Fields[j].IsIgnore {
			continue
		}
		if i < len(fields) {
			fields[i].bind(&meta.Fields[j])
		}
		i++
	}
	if i != len(fields) {
		panic(fmt.Sprintf("dbh: %T does not match the metadata of table %s: generate the code again", r, meta.Table))
	}
	rec.meta, rec.fields = meta, fields
	return r, rec
}

// --- State -------------------------------------------------------------------

// Fields returns every field of the record, in declaration order.
func (r *Record) Fields() []AnyField { return append([]AnyField(nil), r.fields...) }

// Field returns the field of a column, or nil if there is no such column.
func (r *Record) Field(name string) AnyField {
	for _, f := range r.fields {
		if f.Name() == name {
			return f
		}
	}
	return nil
}

// PrimaryKey returns the fields of the primary key; none if the model has no
// key, several if it is composite.
func (r *Record) PrimaryKey() []AnyField {
	var out []AnyField
	for _, f := range r.fields {
		if f.IsPrimaryKey() {
			out = append(out, f)
		}
	}
	return out
}

// IsNew reports whether the record has not been inserted yet.
func (r *Record) IsNew() bool { return r.isNew }

// IsChanged reports whether any field was set since the last load or save.
func (r *Record) IsChanged() bool {
	for _, f := range r.fields {
		if f.IsChanged() {
			return true
		}
	}
	return false
}

// IsDeleted reports whether the record is marked to be deleted, or already is.
func (r *Record) IsDeleted() bool { return r.deleted || r.gone }

// IsStale reports whether the record was saved without refresh. Such a record
// can be read, but saving it is an error until it is loaded again.
func (r *Record) IsStale() bool { return r.stale }

// Delete marks the record to be deleted by the next Save.
func (r *Record) Delete() { r.deleted = true }

// Undelete removes the mark. It does not bring back a row already deleted.
func (r *Record) Undelete() { r.deleted = false }

// Discard drops the unsaved changes and the delete mark.
func (r *Record) Discard() {
	for _, f := range r.fields {
		f.discard()
	}
	r.deleted = false
}

// Existing tells a new record that its row is already in the database, so
// that Save updates it instead of inserting it. It is for keys that the
// application sets, where the record cannot tell; call it right after
// AppendFrom. The fields outside the column list of the recordset go back to
// not being set.
func (r *Record) Existing() {
	if !r.isNew {
		return
	}
	r.isNew = false
	for _, f := range r.fields {
		switch {
		case f.IsAutoIncrement():
		case f.IsPrimaryKey():
			if !f.IsChanged() {
				continue // unknown: Save will say so
			}
			v, err := r.safeValue(f)
			if err == nil {
				err = f.markSaved(v)
			}
			if err != nil {
				f.discard()
			}
		case !r.inScope(f):
			f.discard()
		}
	}
}

// fill gives a new record the values of a model struct, in field order. The
// row exists if its auto-increment key has a value; 0 and -1 are "none".
func (r *Record) fill(values []any) error {
	key := r.PrimaryKey()
	exists := false
	for i, f := range r.fields {
		empty := isEmptyKey(values[i])
		if f.IsAutoIncrement() {
			if !empty {
				f.assign(values[i])
				if f.IsPrimaryKey() {
					exists = true
					if err := f.markSaved(f.Value()); err != nil {
						return err
					}
				}
			}
			continue
		}
		if f.IsPrimaryKey() && len(key) == 1 && empty {
			continue // not set: an INSERT must complain
		}
		f.assign(values[i])
	}
	if exists {
		r.Existing()
		return nil
	}
	for _, f := range r.fields {
		if !r.inScope(f) {
			f.discard()
		}
	}
	return nil
}

// inScope reports whether the recordset of the record works with the column.
func (r *Record) inScope(f AnyField) bool {
	return r.scope == nil || slices.Contains(r.scope, f.Name())
}

func isEmptyKey(v any) bool {
	rv := reflect.ValueOf(v)
	return !rv.IsValid() || rv.IsZero() || rv.CanInt() && rv.Int() == -1
}

// pending reports whether Save would have something to do.
func (r *Record) pending() bool {
	return !r.gone && (r.isNew || r.deleted || r.IsChanged())
}

// --- Saving ------------------------------------------------------------------

// Save writes the record: DELETE if it is marked, INSERT if it is new, UPDATE
// of the changed fields otherwise; with nothing changed it does nothing. An
// INSERT writes the columns of the recordset the record was added to, plus the
// fields that were set, and leaves the rest to the database. The generated key
// is stored in its field.
//
// A failed Save leaves the record as it was. After a successful one inside a
// transaction that is later rolled back, the record is out of step with the
// database: load it again.
func (r *Record) Save(sqx SqlExecutor) error {
	st, err := r.plan()
	if err == nil && r.gone {
		err = errors.New("the row was deleted")
	}
	if err != nil {
		return r.wrap(err)
	}
	if st == nil {
		return nil
	}
	id, err := st.exec(sqx)
	if errors.Is(err, errNoInsertID) {
		// The row is there, but its key is unknown.
		if e := st.settle(nil); e == nil {
			r.stale = true
		}
	}
	if err != nil {
		return r.wrap(err)
	}
	return r.wrap(st.settle(id))
}

func (r *Record) wrap(err error) error {
	if err == nil || r.meta == nil {
		return err
	}
	return fmt.Errorf("%s: %w", r.meta.Table, err)
}

var errNotCreated = errors.New("dbh: the record does not come from a recordset")

var errNoInsertID = errors.New("row inserted, but its new id is not available")

// statement is a planned write. Running it does not touch the record; settle
// does, once the write is known to be final.
type statement struct {
	sql    string // empty: nothing to run, only to settle
	args   []any
	insert *insertPlan
	settle func(id any) error
}

// insertPlan is what several inserts into one table can share.
type insertPlan struct {
	columns []string
	auto    AnyField // the auto-increment field, if any
}

// exec runs the statement and returns the generated id, nil if there is none.
func (s *statement) exec(sqx SqlExecutor) (any, error) {
	if s.sql == "" {
		return nil, nil
	}
	res, err := sqx.Exec(s.sql, s.args...)
	if err != nil {
		return nil, err
	}
	if s.insert == nil || s.insert.auto == nil {
		return nil, nil
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errNoInsertID, err)
	}
	return id, nil
}

// plan decides what saving the record takes. It returns nil when there is
// nothing to do.
func (r *Record) plan() (*statement, error) {
	switch {
	case r.meta == nil:
		return nil, errNotCreated
	case r.stale:
		return nil, errors.New("the record was saved without refresh: load it again before saving")
	case !r.pending():
		return nil, nil
	case r.deleted && r.isNew:
		return &statement{settle: r.settleDelete}, nil
	case r.deleted:
		where, args, err := r.whereKey("delete")
		if err != nil {
			return nil, err
		}
		return &statement{sql: "DELETE FROM " + r.meta.Table + where, args: args, settle: r.settleDelete}, nil
	case r.isNew:
		return r.planInsert()
	}
	return r.planUpdate()
}

func (r *Record) settleDelete(any) error {
	r.gone, r.deleted = true, false
	return nil
}

func (r *Record) planInsert() (*statement, error) {
	ins := &insertPlan{}
	var written []AnyField
	var vals []any
	for _, f := range r.fields {
		if f.IsAutoIncrement() {
			ins.auto = f
			continue
		}
		if f.IsPrimaryKey() && !f.IsChanged() {
			return nil, fmt.Errorf("cannot insert: the primary key %q is not set", f.Name())
		}
		if !r.inScope(f) && !f.IsChanged() {
			continue // left to the database: its default, or NULL
		}
		v, err := r.safeValue(f)
		if err != nil {
			return nil, err
		}
		ins.columns = append(ins.columns, f.Name())
		written = append(written, f)
		vals = append(vals, v)
	}
	args := vals
	if len(ins.columns) == 0 {
		// Nothing but the generated key: NULL makes the database assign it.
		ins.columns, args = []string{ins.auto.Name()}, []any{nil}
	}
	return &statement{
		sql:    insertSQL(r.meta.Table, ins.columns, 1),
		args:   args,
		insert: ins,
		settle: func(id any) error {
			r.isNew = false
			if ins.auto != nil && id != nil {
				if err := ins.auto.markSaved(id); err != nil {
					return err
				}
			}
			return markAllSaved(written, vals)
		},
	}, nil
}

func (r *Record) planUpdate() (*statement, error) {
	where, keyArgs, err := r.whereKey("update")
	if err != nil {
		return nil, err
	}
	var sets []string
	var written []AnyField
	var vals []any
	for _, f := range r.fields {
		if !f.IsChanged() {
			continue
		}
		if f.IsPrimaryKey() {
			return nil, fmt.Errorf("cannot update: the primary key %q of an existing row cannot be changed", f.Name())
		}
		v, err := r.safeValue(f)
		if err != nil {
			return nil, err
		}
		sets = append(sets, f.Name()+" = ?")
		written = append(written, f)
		vals = append(vals, v)
	}
	return &statement{
		sql:    "UPDATE " + r.meta.Table + " SET " + strings.Join(sets, ", ") + where,
		args:   append(append([]any(nil), vals...), keyArgs...),
		settle: func(any) error { return markAllSaved(written, vals) },
	}, nil
}

func markAllSaved(fields []AnyField, vals []any) error {
	for i, f := range fields {
		if err := f.markSaved(vals[i]); err != nil {
			return err
		}
	}
	return nil
}

// safeValue returns what to write for a field, after its write tags.
func (r *Record) safeValue(f AnyField) (any, error) {
	v, err := columnValue(f.Value(), f.Meta())
	if err != nil || v == nil {
		return nil, err
	}
	sw, err := r.meta.GetSafeWriteValue(f.Name(), v)
	return sw.Value, err
}

// whereKey builds the WHERE that finds the row by its primary key, with the
// values the database has.
func (r *Record) whereKey(action string) (string, []any, error) {
	key := r.PrimaryKey()
	if len(key) == 0 {
		return "", nil, fmt.Errorf("cannot %s: the model has no primary key", action)
	}
	conds := make([]string, len(key))
	args := make([]any, len(key))
	for i, f := range key {
		v, err := columnValue(f.OriginalValue(), f.Meta())
		if err != nil {
			return "", nil, err
		}
		if !f.IsLoaded() || v == nil {
			return "", nil, fmt.Errorf("cannot %s: the value of the primary key %q is not known", action, f.Name())
		}
		conds[i], args[i] = f.Name()+" = ?", v
	}
	return " WHERE " + strings.Join(conds, " AND "), args, nil
}

// insertSQL builds an INSERT of n rows.
func insertSQL(table string, columns []string, n int) string {
	row := "(" + strings.Repeat("?, ", len(columns)-1) + "?)"
	return "INSERT INTO " + table + " (" + strings.Join(columns, ", ") + ") VALUES " +
		strings.Repeat(row+", ", n-1) + row
}

// --- Loading -----------------------------------------------------------------

// Refresh reads the row again by its primary key, with the columns it had
// loaded. The record is the same one, with fresh values. Unsaved changes are
// an error: Save or Discard them first. It returns sql.ErrNoRows, wrapped,
// when the row is no longer there.
func (r *Record) Refresh(sqx SqlExecutor) error { return r.wrap(r.refresh(sqx)) }

func (r *Record) refresh(sqx SqlExecutor) error {
	switch {
	case r.meta == nil:
		return errNotCreated
	case r.gone:
		return errors.New("cannot refresh: the row was deleted")
	case r.isNew:
		return errors.New("cannot refresh: the record is not saved yet")
	case r.pending():
		return errUnsaved
	}
	where, args, err := r.whereKey("refresh")
	if err != nil {
		return err
	}

	var loaded []AnyField
	var names []string
	for _, f := range r.fields {
		if f.IsLoaded() {
			loaded = append(loaded, f)
			names = append(names, f.Name())
		}
	}
	rows, err := sqx.Query("SELECT "+strings.Join(names, ", ")+" FROM "+r.meta.Table+where, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return err
		}
		return sql.ErrNoRows
	}
	if err := rows.Scan(scanners(loaded)...); err != nil {
		return err
	}
	r.stale = false
	return rows.Err()
}

var errUnsaved = errors.New("cannot refresh: there are unsaved changes, save or discard them first")

// fieldScanner lets rows.Scan fill a field without making Scan part of its
// public face.
type fieldScanner struct{ f AnyField }

func (s fieldScanner) Scan(src any) error { return s.f.scan(src) }

func scanners(fields []AnyField) []any {
	out := make([]any, len(fields))
	for i, f := range fields {
		out[i] = fieldScanner{f}
	}
	return out
}
