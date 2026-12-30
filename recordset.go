package dbh

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Recordset is a list of records and the query that filled it. It is embedded
// in the Rs<Struct> types that the dbh-table-meta generator writes, which add
// the Query method:
//
//	rs, err := RsUser{}.Query(db, "name, email", "WHERE active = ? ORDER BY name", 1)
//	for _, r := range rs.Rows {
//		fmt.Println(r.Name.Get())
//	}
//
// R is a generated record type, Rec<Struct>.
type Recordset[R any] struct {
	Rows []*R

	source  *recordsetQuery // nil until loaded
	columns []string        // the columns it works with; nil means all
}

// NewRecordset returns an empty recordset that works with the given columns,
// without touching the database. fields is as in Load. The generated
// GetEmpty methods call it.
func NewRecordset[R any](fields string) (Recordset[R], error) {
	names, err := modelOf(new(R)).Dbh_record_meta().recordsetColumns(fields)
	if err != nil {
		return Recordset[R]{}, err
	}
	return Recordset[R]{Rows: []*R{}, columns: names}, nil
}

type recordsetQuery struct {
	fields, tail string
	args         []any
}

// maxBatchArgs caps the placeholders of a multi-row INSERT, under the lowest
// limit of the supported databases.
const maxBatchArgs = 900

// Load runs a SELECT over the table of the model and replaces the rows with
// the result. The generated Query method calls it on a new recordset.
//
// fields is a comma-separated list of column names; empty or "*" means every
// column of the model. The primary key is always loaded, asked for or not.
//
// tail is what follows the table name, verbatim: WHERE, ORDER BY, LIMIT, all
// optional. args are the values of its placeholders. Never build tail from
// external input: pass the values through args.
//
// If it fails, the recordset stays as it was.
func (rs *Recordset[R]) Load(sqx SqlExecutor, fields, tail string, args ...any) error {
	meta := modelOf(new(R)).Dbh_record_meta()
	names, err := meta.recordsetColumns(fields)
	if err != nil {
		return err
	}
	q := "SELECT " + strings.Join(names, ", ") + " FROM " + meta.Table
	if t := strings.TrimSpace(tail); t != "" {
		q += " " + t
	}

	rows, err := sqx.Query(q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()

	out := []*R{}
	for rows.Next() {
		r, rec := bindRecord[R](&meta)
		loaded := make([]AnyField, len(names))
		for i, n := range names {
			loaded[i] = rec.Field(n)
		}
		if err := rows.Scan(scanners(loaded)...); err != nil {
			return err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rs.Rows = out
	rs.source = &recordsetQuery{fields, tail, slices.Clone(args)}
	rs.columns = names
	return nil
}

// Refresh runs the query of the recordset again and replaces its rows. The
// records it had are no longer part of it. Unsaved changes are an error: save
// or Discard them first. If it fails, the recordset stays as it was.
func (rs *Recordset[R]) Refresh(sqx SqlExecutor) error {
	if rs.source == nil {
		return errors.New("cannot refresh: the recordset was not loaded with a query")
	}
	for _, rec := range rs.records() {
		if rec.pending() {
			return rec.wrap(errUnsaved)
		}
	}
	return rs.Load(sqx, rs.source.fields, rs.source.tail, rs.source.args...)
}

// Count returns the number of rows held, not the rows of the table. It
// includes the ones marked as deleted until they are saved.
func (rs *Recordset[R]) Count() int { return len(rs.Rows) }

// Get returns the row at pos, counting from 0, or nil if there is none.
func (rs *Recordset[R]) Get(pos int) *R {
	if pos < 0 || pos >= len(rs.Rows) {
		return nil
	}
	return rs.Rows[pos]
}

// Append adds an empty new record at the end and returns it. Saving it writes
// the columns of the recordset and any other field that was set.
func (rs *Recordset[R]) Append() *R {
	r := newRecord[R]()
	recordOf(r).scope = rs.columns
	rs.Rows = append(rs.Rows, r)
	return r
}

// AppendValues adds a record with the values of a model struct, one per
// field and in order. The values of the columns the recordset does not work
// with are left out. The generated AppendFrom method calls it.
func (rs *Recordset[R]) AppendValues(values ...any) *R {
	r := newRecord[R]()
	rec := recordOf(r)
	if len(values) != len(rec.fields) {
		panic(fmt.Sprintf("dbh: %T has %d fields, got %d values", r, len(rec.fields), len(values)))
	}
	rec.scope = rs.columns
	if err := rec.fill(values); err != nil {
		panic(fmt.Sprintf("dbh: %T: %v", r, err))
	}
	rs.Rows = append(rs.Rows, r)
	return r
}

// Discard drops every unsaved change: the new records leave the recordset,
// and the rest go back to what the database had.
func (rs *Recordset[R]) Discard() {
	rs.Rows = slices.DeleteFunc(rs.Rows, func(r *R) bool { return r != nil && recordOf(r).isNew })
	for _, rec := range rs.records() {
		rec.Discard()
	}
}

// SaveAll saves every record with something pending, in order and all or
// nothing: handed a connection it runs in its own transaction; handed a
// transaction it uses that one, and undoing it after an error is up to the
// caller. The records are updated only when everything went well, so a failed
// SaveAll can be corrected and repeated. The deleted rows leave the recordset.
func (rs *Recordset[R]) SaveAll(sqx SqlExecutor) error { return rs.saveAll(sqx, false) }

// SaveAllNoRefresh is SaveAll with several rows per INSERT, as long as they
// follow each other and write the same columns. It is faster
// but does not bring the generated keys back. Every record is left stale: it
// can be read, but not saved until it is loaded again, usually with Refresh.
func (rs *Recordset[R]) SaveAllNoRefresh(sqx SqlExecutor) error { return rs.saveAll(sqx, true) }

func (rs *Recordset[R]) saveAll(sqx SqlExecutor, batch bool) error {
	type planned struct {
		row int
		rec *Record
		st  *statement
		id  any
	}
	var todo []*planned
	for i, r := range rs.Rows {
		if r == nil {
			continue
		}
		rec := recordOf(r)
		st, err := rec.plan()
		if err != nil {
			return rec.wrap(fmt.Errorf("row %d: %w", i, err))
		}
		if st != nil {
			todo = append(todo, &planned{row: i, rec: rec, st: st})
		}
	}

	run := func(tx SqlExecutor) error {
		for i := 0; i < len(todo); {
			p := todo[i]
			n := 1
			if batch && p.st.insert != nil {
				limit := max(1, maxBatchArgs/len(p.st.args))
				for n < limit && i+n < len(todo) && todo[i+n].st.insert != nil &&
					slices.Equal(todo[i+n].st.insert.columns, p.st.insert.columns) {
					n++
				}
			}
			var err error
			if n == 1 && !(batch && p.st.insert != nil) {
				p.id, err = p.st.exec(tx)
			} else {
				var args []any
				for _, q := range todo[i : i+n] {
					args = append(args, q.st.args...)
				}
				_, err = tx.Exec(insertSQL(p.rec.meta.Table, p.st.insert.columns, n), args...)
			}
			if err != nil {
				where := fmt.Sprintf("row %d", p.row)
				if n > 1 {
					where = fmt.Sprintf("rows %d to %d", p.row, todo[i+n-1].row)
				}
				return p.rec.wrap(fmt.Errorf("%s: %w", where, err))
			}
			i += n
		}
		return nil
	}
	if len(todo) > 0 {
		if err := inTx(sqx, run); err != nil {
			return err
		}
	}

	var errs []error
	for _, p := range todo {
		if err := p.st.settle(p.id); err != nil {
			errs = append(errs, p.rec.wrap(fmt.Errorf("row %d: %w", p.row, err)))
		}
	}
	rs.Rows = slices.DeleteFunc(rs.Rows, func(r *R) bool { return r != nil && recordOf(r).gone })
	if batch {
		for _, rec := range rs.records() {
			rec.stale = true
		}
	}
	return errors.Join(errs...)
}

// inTx runs fn in a transaction, reusing the one it is handed.
func inTx(sqx SqlExecutor, fn func(tx SqlExecutor) error) error {
	if tx, ok := sqx.(*Tx); ok {
		return fn(tx)
	}
	return WithTx(sqx, func(tx *sql.Tx) error { return fn(tx) })
}

func recordOf(r any) *Record {
	rec, _ := modelOf(r).Dbh_record_bind()
	return rec
}

func (rs *Recordset[R]) records() []*Record {
	out := make([]*Record, 0, len(rs.Rows))
	for _, r := range rs.Rows {
		if r != nil {
			out = append(out, recordOf(r))
		}
	}
	return out
}

// recordsetColumns resolves the field list of a recordset query: the primary
// key columns first, then the requested ones, without repeats.
func (t TableMeta) recordsetColumns(fields string) ([]string, error) {
	var pk, all []string
	for _, f := range t.Fields {
		if f.IsIgnore {
			continue
		}
		all = append(all, f.Name)
		if f.IsPrimaryKey {
			pk = append(pk, f.Name)
		}
	}
	if len(all) == 0 {
		return nil, errors.New(t.Table + ": the model has no columns to load")
	}

	fields = strings.TrimSpace(fields)
	if fields == "" || fields == "*" {
		return all, nil
	}

	names := pk
	for n := range strings.SplitSeq(fields, ",") {
		n = strings.TrimSpace(n)
		if !slices.Contains(all, n) {
			return nil, fmt.Errorf("%s: unknown field %q", t.Table, n)
		}
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	return names, nil
}
