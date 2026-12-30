package dbh

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// --- What the generator writes, by hand --------------------------------------

type visit struct {
	Id      int64
	Name    string
	Score   *int64
	Comment sql.NullString
	Seen_at time.Time
	Day     string
}

type recVisit struct {
	Record
	Id      AutoField[int64]
	Name    Field[string]
	Score   Field[*int64]
	Comment Field[sql.NullString]
	Seen_at Field[time.Time]
	Day     Field[string]
}

func newRecVisit() *recVisit { return newRecord[recVisit]() }

func (r *recVisit) Naked() *visit {
	return &visit{r.Id.Get(), r.Name.Get(), r.Score.Get(), r.Comment.Get(), r.Seen_at.Get(), r.Day.Get()}
}

func (r *recVisit) Dbh_record_meta() TableMeta {
	return TableMeta{
		Table: "visits",
		Fields: []TableMetaField{
			{Name: "id", GoField: "Id", Type: TypeBigInt, IsPrimaryKey: true, AutoInc: true},
			{Name: "photo", GoField: "Photo", Type: TypeText, IsIgnore: true},
			{Name: "name", GoField: "Name", Type: TypeVarchar, MaxSize: 10, Trim: TrimBoth, Overflow: OverflowError},
			{Name: "score", GoField: "Score", Type: TypeInt},
			{Name: "comment", GoField: "Comment", Type: TypeText},
			{Name: "seen_at", GoField: "Seen_at", Type: TypeTimestamp},
			{Name: "day", GoField: "Day", Type: TypeDate, ValidateDate: true},
		},
	}
}

func (r *recVisit) Dbh_record_bind() (*Record, []AnyField) {
	return &r.Record, []AnyField{&r.Id, &r.Name, &r.Score, &r.Comment, &r.Seen_at, &r.Day}
}

type rsVisit struct{ Recordset[recVisit] }

func (rsVisit) Query(sqx SqlExecutor, fields, tail string, args ...any) (rsVisit, error) {
	var rs rsVisit
	err := rs.Load(sqx, fields, tail, args...)
	return rs, err
}

// recLine has a composite key that the application sets.
type recLine struct {
	Record
	Doc Field[string]
	Pos Field[int64]
	Qty Field[int64]
}

func (r *recLine) Dbh_record_meta() TableMeta {
	return TableMeta{Table: "lines", Fields: []TableMetaField{
		{Name: "doc", Type: TypeVarchar, IsPrimaryKey: true, Case: CaseUpper},
		{Name: "pos", Type: TypeInt, IsPrimaryKey: true},
		{Name: "qty", Type: TypeInt},
	}}
}

func (r *recLine) Dbh_record_bind() (*Record, []AnyField) {
	return &r.Record, []AnyField{&r.Doc, &r.Pos, &r.Qty}
}

type recLog struct {
	Record
	Line Field[string]
}

func (r *recLog) Dbh_record_meta() TableMeta {
	return TableMeta{Table: "log", Fields: []TableMetaField{{Name: "line", Type: TypeText}}}
}

func (r *recLog) Dbh_record_bind() (*Record, []AnyField) { return &r.Record, []AnyField{&r.Line} }

// --- Helpers -----------------------------------------------------------------

func open(t *testing.T, fake *fakeDB) *sql.DB {
	t.Helper()
	conn := fake.open()
	t.Cleanup(func() { conn.Close() })
	return conn
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wantErr(t *testing.T, err error, text string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), text) {
		t.Errorf("want an error containing %q, got %v", text, err)
	}
}

func wantExecs(t *testing.T, fake *fakeDB, want ...string) {
	t.Helper()
	if !slices.Equal(fake.execs, want) {
		t.Errorf("statements:\n got %q\nwant %q", fake.execs, want)
	}
}

// twoVisits is a database that answers with two rows of id and name.
func twoVisits() *fakeDB {
	return &fakeDB{
		columns:  []string{"id", "name"},
		row:      []driver.Value{int64(1), "Ann"},
		moreRows: [][]driver.Value{{int64(2), "Bob"}},
	}
}

func twoLoaded(t *testing.T) (*fakeDB, *sql.DB, rsVisit) {
	t.Helper()
	fake := twoVisits()
	conn := open(t, fake)
	rs, err := rsVisit{}.Query(conn, "name", "WHERE score > ? LIMIT ?", 5, 10)
	ok(t, err)
	return fake, conn, rs
}

// --- Loading -----------------------------------------------------------------

func TestRecordsetSubset(t *testing.T) {
	fake, _, rs := twoLoaded(t)

	if want := "SELECT id, name FROM visits WHERE score > ? LIMIT ?"; fake.queries[0] != want {
		t.Errorf("query: %q", fake.queries[0])
	}
	if !reflect.DeepEqual(fake.queryArgs[0], []driver.Value{int64(5), int64(10)}) {
		t.Errorf("args: %#v", fake.queryArgs[0])
	}
	if rs.Count() != 2 || rs.Get(0).Id.Get() != 1 || rs.Get(1).Name.Get() != "Bob" {
		t.Errorf("rows: %+v", rs.Rows)
	}
	if rs.Get(-1) != nil || rs.Get(2) != nil {
		t.Error("Get out of range must return nil")
	}
	r := rs.Get(0)
	if !r.Name.IsLoaded() || r.Day.IsLoaded() || r.Day.IsNull() || r.IsNew() || r.IsChanged() {
		t.Error("wrong state after loading a subset")
	}
}

func TestRecordsetAllFieldsAndNulls(t *testing.T) {
	seen := time.Date(2026, 2, 28, 10, 0, 0, 0, time.UTC)
	fake := &fakeDB{
		columns: []string{"id", "name", "score", "comment", "seen_at", "day"},
		row:     []driver.Value{int64(1), nil, nil, nil, nil, nil},
		moreRows: [][]driver.Value{
			{int64(2), "", int64(9), "hi", seen, seen},
			{int64(3), []byte("x"), []byte("7"), []byte("y"), []byte("2026-02-28 10:00:00"), []byte("2026-02-28")},
		},
	}
	conn := open(t, fake)
	for _, fields := range []string{"", " * "} {
		var rs rsVisit
		rs, err := rs.Query(conn, fields, "")
		ok(t, err)

		null, full, text := rs.Get(0), rs.Get(1), rs.Get(2)
		for _, f := range null.Fields()[1:] {
			if !f.IsNull() || !f.IsLoaded() {
				t.Errorf("%s: NULL not seen", f.Name())
			}
		}
		if n := null.Naked(); n.Name != "" || n.Score != nil || n.Comment.Valid || !n.Seen_at.IsZero() {
			t.Errorf("NULLs: %+v", n)
		}
		if full.Name.IsNull() {
			t.Error("an empty string is not NULL")
		}
		for _, r := range []*recVisit{full, text} {
			if n := r.Naked(); !n.Seen_at.Equal(seen) || n.Day != "2026-02-28" {
				t.Errorf("dates: %+v", n)
			}
		}
		if *full.Score.Get() != 9 || full.Comment.Get().String != "hi" || *text.Score.Get() != 7 {
			t.Error("wrong values")
		}
	}
	if want := "SELECT id, name, score, comment, seen_at, day FROM visits"; fake.queries[1] != want {
		t.Errorf("query: %q", fake.queries[1])
	}
}

func TestRecordsetLoadErrors(t *testing.T) {
	fake := &fakeDB{columns: []string{"id"}, row: []driver.Value{int64(1)}, rowsErr: errors.New("connection lost")}
	conn := open(t, fake)
	for _, fields := range []string{"nmae", "name,", "*, name", "photo"} {
		_, err := rsVisit{}.Query(conn, fields, "")
		wantErr(t, err, "unknown field")
	}
	if len(fake.queries) != 0 {
		t.Errorf("a bad field list must not reach the database: %q", fake.queries)
	}
	rs, err := rsVisit{}.Query(conn, "id", "")
	if !errors.Is(err, fake.rowsErr) || rs.Count() != 0 {
		t.Errorf("a failure halfway is an error, not a shorter list: %v", err)
	}
	if _, err := (rsVisit{}).Query(&NullSqlExecutor{}, "", ""); err == nil {
		t.Error("the error of the executor must come back")
	}

	empty := open(t, &fakeDB{columns: []string{"id"}})
	rs, err = rsVisit{}.Query(empty, "id, id", "")
	if err != nil || rs.Rows == nil || rs.Count() != 0 {
		t.Errorf("no rows: %v, %v", rs, err)
	}
}

// --- Fields ------------------------------------------------------------------

func TestFieldSetAndOriginal(t *testing.T) {
	_, _, rs := twoLoaded(t)
	r := rs.Get(0)

	r.Name.Set("Eve")
	r.Name.Set("Zoe")
	if r.Name.Get() != "Zoe" || r.Name.Original() != "Ann" || !r.Name.IsChanged() || !r.IsChanged() {
		t.Error("Set must keep the first original")
	}
	r.Discard()
	if r.Name.Get() != "Ann" || r.Name.IsChanged() || r.IsChanged() {
		t.Error("Discard must bring the original back")
	}

	r.Score.Set(new(int64(9)))
	if r.Score.IsNull() || r.Score.Original() != nil {
		t.Error("a pointer with a value is not NULL")
	}
	r.Score.Set(nil)
	if !r.Score.IsNull() {
		t.Error("nil is NULL")
	}
}

func TestSetValue(t *testing.T) {
	r := newRecVisit()
	ok(t, r.Field("score").SetValue("12"))
	ok(t, r.Field("name").SetValue(5))
	ok(t, r.Field("seen_at").SetValue("2026-02-28"))
	if *r.Score.Get() != 12 || r.Name.Get() != "5" || r.Seen_at.Get().Day() != 28 {
		t.Errorf("conversions: %+v", r.Naked())
	}
	ok(t, r.Field("score").SetValue(nil))
	if !r.Score.IsNull() {
		t.Error("nil must be NULL")
	}
	wantErr(t, r.Field("score").SetValue("abc"), "score")
	wantErr(t, r.Field("name").SetValue(nil), "cannot hold NULL")
	wantErr(t, r.Field("id").SetValue(1), "auto-increment")
	if r.Field("nope") != nil {
		t.Error("an unknown field must be nil")
	}
	if k := r.PrimaryKey(); len(k) != 1 || k[0].Name() != "id" || !k[0].IsAutoIncrement() {
		t.Errorf("key: %v", k)
	}
}

// --- Saving one record -------------------------------------------------------

func TestRecordInsertThenUpdate(t *testing.T) {
	fake := &fakeDB{lastInsertID: 42}
	conn := open(t, fake)

	r := newRecVisit()
	r.Name.Set(" Ann ")
	r.Seen_at.Set(time.Date(2026, 2, 28, 10, 0, 0, 0, time.UTC))
	ok(t, r.Save(conn))
	if r.Id.Get() != 42 || r.IsNew() || r.IsChanged() || !r.Day.IsLoaded() || !r.Score.IsNull() {
		t.Error("wrong state after the insert")
	}
	if want := []driver.Value{"Ann", nil, nil, "2026-02-28 10:00:00", ""}; !reflect.DeepEqual(fake.execArgs[0], want) {
		t.Errorf("insert args: %#v", fake.execArgs[0])
	}

	ok(t, r.Save(conn)) // nothing changed
	r.Day.Set("")
	r.Score.Set(new(int64(3)))
	ok(t, r.Save(conn))
	wantExecs(t, fake,
		"INSERT INTO visits (name, score, comment, seen_at, day) VALUES (?, ?, ?, ?, ?)",
		"UPDATE visits SET score = ?, day = ? WHERE id = ?")
	if want := []driver.Value{int64(3), "", int64(42)}; !reflect.DeepEqual(fake.execArgs[1], want) {
		t.Errorf("update args: %#v", fake.execArgs[1])
	}
	if *r.Score.Original() != 3 {
		t.Error("what was saved must become the original")
	}
}

func TestRecordSaveErrors(t *testing.T) {
	fake, conn, rs := twoLoaded(t)
	r := rs.Get(0)

	r.Name.Set("much too long a name")
	wantErr(t, r.Save(conn), "exceeds max size")
	r.Name.Set("Eve")
	r.Day.Set("not a date")
	wantErr(t, r.Save(conn), "invalid date")
	r.Day.Set("2026-02-28")
	fake.execErr = errors.New("server gone")
	if err := r.Save(conn); !errors.Is(err, fake.execErr) {
		t.Errorf("got %v", err)
	}
	if !r.Name.IsChanged() || r.Name.Original() != "Ann" {
		t.Error("a failed save must leave the record as it was")
	}
	fake.execErr = nil
	ok(t, r.Save(conn))

	wantErr(t, new(recVisit).Save(conn), "does not come from a recordset")

	// The row went in, but nobody knows its key: it must not go in twice.
	fake.lastInsertIDErr = errors.New("not supported")
	n := newRecVisit()
	if err := n.Save(conn); !errors.Is(err, fake.lastInsertIDErr) || !n.IsStale() {
		t.Errorf("got %v", err)
	}
	wantErr(t, n.Save(conn), "without refresh")
}

func TestRecordOtherKeys(t *testing.T) {
	fake := &fakeDB{}
	conn := open(t, fake)

	l := newRecord[recLine]()
	l.Doc.Set("a1")
	wantErr(t, l.Save(conn), `primary key "pos" is not set`)
	l.Pos.Set(1)
	ok(t, l.Save(conn))
	l.Qty.Set(5)
	ok(t, l.Save(conn))
	l.Pos.Set(2)
	wantErr(t, l.Save(conn), "cannot be changed")
	l.Delete()
	ok(t, l.Save(conn))
	wantExecs(t, fake,
		"INSERT INTO lines (doc, pos, qty) VALUES (?, ?, ?)",
		"UPDATE lines SET qty = ? WHERE doc = ? AND pos = ?",
		"DELETE FROM lines WHERE doc = ? AND pos = ?")
	// The key is looked up as it was stored: in upper case.
	if want := []driver.Value{"A1", int64(1)}; !reflect.DeepEqual(fake.execArgs[2], want) {
		t.Errorf("delete args: %#v", fake.execArgs[2])
	}

	g := newRecord[recLog]()
	ok(t, g.Save(conn))
	g.Line.Set("x")
	wantErr(t, g.Save(conn), "no primary key")
	g.Delete()
	wantErr(t, g.Save(conn), "no primary key")
}

func TestRecordDelete(t *testing.T) {
	fake, conn, rs := twoLoaded(t)
	r := rs.Get(0)
	r.Delete()
	r.Undelete()
	ok(t, r.Save(conn))
	r.Delete()
	r.Name.Set("ignored")
	ok(t, r.Save(conn))
	wantErr(t, r.Save(conn), "was deleted")
	wantErr(t, r.Refresh(conn), "was deleted")
	if !r.IsDeleted() {
		t.Error("it must stay deleted")
	}
	n := newRecVisit()
	n.Delete()
	ok(t, n.Save(conn)) // never reached the database
	wantExecs(t, fake, "DELETE FROM visits WHERE id = ?")

	ok(t, rs.SaveAll(conn))
	if rs.Count() != 1 || len(fake.execs) != 1 {
		t.Error("SaveAll must drop the deleted row without deleting it again")
	}
}

func TestRecordRefresh(t *testing.T) {
	fake, conn, rs := twoLoaded(t)
	r := rs.Get(1)
	r.Name.Set("x")
	wantErr(t, r.Refresh(conn), "unsaved changes")
	r.Discard()
	fake.row = []driver.Value{int64(2), "Fresh"}
	ok(t, r.Refresh(conn))
	if r.Name.Get() != "Fresh" {
		t.Error("not refreshed")
	}
	if want := "SELECT id, name FROM visits WHERE id = ?"; fake.queries[1] != want {
		t.Errorf("query: %q", fake.queries[1])
	}
	fake.row = nil
	if err := r.Refresh(conn); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("got %v", err)
	}
	wantErr(t, newRecVisit().Refresh(conn), "not saved yet")
}

// --- Saving a recordset ------------------------------------------------------

func TestSaveAll(t *testing.T) {
	fake, conn, rs := twoLoaded(t)
	fake.lastInsertID = 7
	rs.Get(0).Name.Set("Eve")
	rs.Get(1).Delete()
	n := rs.Append()
	n.Name.Set("Luis")
	if rs.Count() != 3 || !n.IsNew() {
		t.Error("Append must add a new record")
	}

	ok(t, rs.SaveAll(conn))
	wantExecs(t, fake,
		"UPDATE visits SET name = ? WHERE id = ?",
		"DELETE FROM visits WHERE id = ?",
		"INSERT INTO visits (name) VALUES (?)")
	if rs.Count() != 2 || rs.Get(1) != n || n.Id.Get() != 7 || fake.begins != 1 || fake.commits != 1 {
		t.Errorf("count %d, id %d, begins %d, commits %d", rs.Count(), n.Id.Get(), fake.begins, fake.commits)
	}
	ok(t, rs.SaveAll(conn))
	if len(fake.execs) != 3 || fake.begins != 1 {
		t.Error("with nothing pending there is nothing to do")
	}
}

func TestSaveAllIsAllOrNothing(t *testing.T) {
	fake, conn, rs := twoLoaded(t)
	fake.failAt = 2
	n := rs.Append()
	rs.Get(0).Name.Set("Eve")
	wantErr(t, rs.SaveAll(conn), "visits: row 2: exec failed")
	if fake.rollbacks != 1 || fake.commits != 0 || !n.IsNew() || !rs.Get(0).IsChanged() {
		t.Error("a failed SaveAll must leave everything as it was")
	}

	rs.Get(1).Name.Set("much too long a name")
	before := len(fake.execs)
	wantErr(t, rs.SaveAll(conn), "visits: row 1: visits.name exceeds")
	if len(fake.execs) != before {
		t.Error("a bad value must be caught before writing anything")
	}
}

func TestSaveAllInsideATransaction(t *testing.T) {
	fake, conn, rs := twoLoaded(t)
	rs.Get(0).Name.Set("Eve")
	ok(t, New(conn, SQLite).WithTx(func(tx *Tx) error { return rs.SaveAll(tx) }))
	rs.Get(0).Name.Set("Zoe")
	ok(t, WithTx(conn, func(tx *sql.Tx) error { return rs.SaveAll(tx) }))
	if fake.begins != 2 || fake.commits != 2 {
		t.Errorf("the open transaction must be reused: %d begins", fake.begins)
	}
}

func TestSaveAllNoRefresh(t *testing.T) {
	fake, conn, rs := twoLoaded(t)
	rs.Append().Name.Set("a")
	rs.Append().Name.Set("b")
	rs.Get(0).Name.Set("Eve")
	ok(t, rs.SaveAllNoRefresh(conn))
	wantExecs(t, fake,
		"UPDATE visits SET name = ? WHERE id = ?",
		"INSERT INTO visits (name) VALUES (?), (?)")

	for _, r := range rs.Rows {
		if !r.IsStale() {
			t.Error("every record must be stale")
		}
	}
	wantErr(t, rs.SaveAll(conn), "without refresh")
	wantErr(t, rs.Get(1).Save(conn), "without refresh")

	// By its key, a row that was loaded opens again; an inserted one cannot.
	fake.moreRows = nil
	ok(t, rs.Get(0).Refresh(conn))
	ok(t, rs.Get(0).Save(conn))
	wantErr(t, rs.Get(2).Refresh(conn), "is not known")

	ok(t, rs.Refresh(conn))
	if rs.Count() != 1 || rs.Get(0).IsStale() {
		t.Error("Refresh must replace the rows")
	}
	last := len(fake.queries) - 1
	if fake.queries[last] != fake.queries[0] || !reflect.DeepEqual(fake.queryArgs[last], fake.queryArgs[0]) {
		t.Error("Refresh must run the same query")
	}
}

func TestSaveAllNoRefreshSplitsBatches(t *testing.T) {
	fake := &fakeDB{}
	conn := open(t, fake)
	var rs rsVisit
	for range 400 {
		rs.Append()
	}
	ok(t, rs.SaveAllNoRefresh(conn))
	total := 0
	for _, a := range fake.execArgs {
		if len(a) > maxBatchArgs {
			t.Errorf("%d placeholders", len(a))
		}
		total += len(a)
	}
	if total != 400*5 || len(fake.execs) != 3 {
		t.Errorf("%d values in %d statements", total, len(fake.execs))
	}
	wantErr(t, rs.Refresh(conn), "not loaded with a query")
}

func TestRecordsetRefreshAndDiscard(t *testing.T) {
	_, conn, rs := twoLoaded(t)
	rs.Append()
	wantErr(t, rs.Refresh(conn), "unsaved changes")
	rs.Get(0).Name.Set("Eve")
	rs.Get(1).Delete()
	rs.Discard()
	if rs.Count() != 2 || rs.Get(0).Name.Get() != "Ann" || rs.Get(1).IsDeleted() {
		t.Error("Discard must undo everything")
	}
	ok(t, rs.Refresh(conn))
}

// --- From a struct -----------------------------------------------------------

func (rsVisit) GetEmpty(fields string) (rsVisit, error) {
	rs, err := NewRecordset[recVisit](fields)
	return rsVisit{rs}, err
}

func (rs *rsVisit) AppendFrom(m *visit) *recVisit {
	return rs.AppendValues(m.Id, m.Name, m.Score, m.Comment, m.Seen_at, m.Day)
}

func TestAppendFrom(t *testing.T) {
	fake := &fakeDB{lastInsertID: 8}
	conn := open(t, fake)

	_, err := rsVisit{}.GetEmpty("nmae")
	wantErr(t, err, "unknown field")
	rs, err := rsVisit{}.GetEmpty("name, day")
	ok(t, err)
	if rs.Count() != 0 || rs.Rows == nil {
		t.Error("it must be empty")
	}

	old := rs.AppendFrom(&visit{Id: 5, Name: "Ann", Day: "2026-02-28", Score: new(int64(1))})
	zero := rs.AppendFrom(&visit{Name: "Bob", Score: new(int64(2))})
	minus := rs.AppendFrom(&visit{Id: -1})
	if old.IsNew() || old.Score.IsChanged() || !zero.IsNew() || !minus.IsNew() || minus.Id.Get() != 0 {
		t.Error("wrong state")
	}
	ok(t, rs.SaveAll(conn))
	insert := "INSERT INTO visits (name, day) VALUES (?, ?)"
	wantExecs(t, fake, "UPDATE visits SET name = ?, day = ? WHERE id = ?", insert, insert)
	if want := []driver.Value{"Ann", "2026-02-28", int64(5)}; !reflect.DeepEqual(fake.execArgs[0], want) {
		t.Errorf("update args: %#v", fake.execArgs[0])
	}
	if zero.Id.Get() != 8 || zero.Score.IsLoaded() || zero.Score.Get() != nil {
		t.Error("an insert must bring the id and leave the other columns alone")
	}

	// A plain empty recordset works with every column, and a loaded one with
	// the columns of its query.
	var all rsVisit
	if r := all.AppendFrom(&visit{Id: 5}); !r.Score.IsChanged() {
		t.Error("every column expected")
	}
	_, _, loaded := twoLoaded(t)
	if r := loaded.AppendFrom(&visit{Id: 5}); !r.Name.IsChanged() || r.Day.IsChanged() {
		t.Error("the columns of the query expected")
	}
}

// An INSERT writes the columns of the recordset and the fields that were set.
func TestInsertColumns(t *testing.T) {
	fake := &fakeDB{}
	conn := open(t, fake)
	rs, err := rsVisit{}.GetEmpty("name")
	ok(t, err)
	rs.Append()
	rs.Append().Day.Set("2026-02-28")
	rs.AppendFrom(&visit{Name: "Ann", Day: "not a date"}) // left out: not validated
	rs.AppendFrom(&visit{Name: "Bob"}).Score.Set(new(int64(3)))
	ok(t, rs.SaveAll(conn))
	wantExecs(t, fake,
		"INSERT INTO visits (name) VALUES (?)",
		"INSERT INTO visits (name, day) VALUES (?, ?)",
		"INSERT INTO visits (name) VALUES (?)",
		"INSERT INTO visits (name, score) VALUES (?, ?)")

	// Only the key, which the database gives.
	fake.execs = nil
	rs, err = rsVisit{}.GetEmpty("id")
	ok(t, err)
	rs.Append()
	ok(t, rs.SaveAll(conn))
	wantExecs(t, fake, "INSERT INTO visits (id) VALUES (?)")

	// "*": every column.
	fake.execs = nil
	all := "INSERT INTO visits (name, score, comment, seen_at, day) VALUES (?, ?, ?, ?, ?)"
	rs, err = rsVisit{}.GetEmpty("*")
	ok(t, err)
	rs.Append()
	ok(t, rs.SaveAll(conn))
	wantExecs(t, fake, all)
}

func TestSaveAllNoRefreshSameColumns(t *testing.T) {
	fake := &fakeDB{}
	conn := open(t, fake)
	rs, err := rsVisit{}.GetEmpty("name")
	ok(t, err)
	rs.Append().Name.Set("a")
	rs.Append().Name.Set("b")
	rs.Append().Day.Set("2026-02-28")
	rs.Append().Name.Set("c")
	ok(t, rs.SaveAllNoRefresh(conn))
	wantExecs(t, fake,
		"INSERT INTO visits (name) VALUES (?), (?)",
		"INSERT INTO visits (name, day) VALUES (?, ?)",
		"INSERT INTO visits (name) VALUES (?)")
}

func TestAppendFromExisting(t *testing.T) {
	fake := &fakeDB{}
	conn := open(t, fake)
	rs, err := NewRecordset[recLine]("qty")
	ok(t, err)
	rs.AppendValues("a", int64(1), int64(5))
	rs.AppendValues("b", int64(0), int64(6)).Existing()
	ok(t, rs.SaveAll(conn))
	wantExecs(t, fake,
		"INSERT INTO lines (doc, pos, qty) VALUES (?, ?, ?)",
		"UPDATE lines SET qty = ? WHERE doc = ? AND pos = ?")
	if want := []driver.Value{int64(6), "B", int64(0)}; !reflect.DeepEqual(fake.execArgs[1], want) {
		t.Errorf("update args: %#v", fake.execArgs[1])
	}
	n := newRecVisit()
	n.Existing()
	n.Name.Set("x")
	wantErr(t, n.Save(conn), "is not known")
}

func TestSaveKeepsWhatWasWritten(t *testing.T) {
	conn := open(t, &fakeDB{lastInsertID: 1})
	r := newRecVisit()
	r.Name.Set("  Ann ")
	ok(t, r.Save(conn))
	if r.Name.Get() != "Ann" || r.Name.Original() != "Ann" {
		t.Errorf("got %q", r.Name.Get())
	}
}
