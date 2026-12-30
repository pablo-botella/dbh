---
mkskill:
  pos: 220
  in: ai*
---

## API — TableMeta

```go
type TableMeta struct {
    Table        string
    Group        string                 // free label; dbh gives it no meaning
    Fields       []TableMetaField
    ExtraColumns []TableMetaExtraColumn // schema-only, no Go struct field
    Constraints  []string               // carried, NOT emitted by Build*
    Indexes      []TableMetaIndex
    ForeignKeys  []TableMetaFK
}
type HasMeta interface { Meta() TableMeta }
type Ignore struct{}                    // field type: schema-only column

func (t TableMeta) BuildCreateTable(dbType DbType) string
func (t TableMeta) BuildIndexes(dbType DbType) []string
func (t TableMeta) BuildAlterFKs(dbType DbType) []string  // MySQL only; nil on SQLite
func ColumnTypeDDL(t ColumnType, maxSize int, dbType DbType) string
func (f TableMetaField) TypeDDL(dbType DbType) string     // the same, decimals included

func (t TableMeta) QueryById(sqx SqlExecutor, id int64, fields ...string) (map[string]any, error)
func (t TableMeta) Query(sqx SqlExecutor, where string, args []any, fields ...string) (map[string]any, error)
func (t TableMeta) GetSafeWriteValue(name string, val any) (SafeWriteValue, error)
func (t TableMeta) FieldByName(name string) *TableMetaField
func (t TableMeta) WritableFieldNames() []string
```

- `Meta()` is **generated**, never hand-written: run `dbh-table-meta`
  after touching a model struct, its tags or its info JSON. Do not edit
  the generated files.
- A model is a struct named by a `//dbh:generate-table-meta-model
  <Struct>` comment in its file, plus a method
  `Dbh_generate_table_meta_model_info() string` returning ONE JSON string
  literal (the generator reads the source; it does not run it).
- `sql` tag tokens (space-separated): a type — `bigint` `int` `tinyint`
  `text` `date` `timestamp` `json` `varchar(N)` `char(N)` `decimal(N,D)`
  — and `pk`, `autoinc`, `not_null`, `unique`, `default:X`, `name:X`. No
  tag = not a column. `char` and `decimal` exist since v0.1.3.
- `decimal(N,D)` (no space after the comma) goes in a `float64` or a
  `string`, never in an integer unless D is 0. Written as text with D
  decimals, rounded half away from zero; a value that does not fit is an
  error. `Query`/`QueryById` return it as a string. SQLite: `NUMERIC`,
  stored as floating point.
- `fixed64.Money64` / `fixed64.Percent64` fields: in a `decimal` column
  the generator sets `GoDecimals` (4 / 2) and dbh converts; in a `bigint`
  column the raw integer is stored. No tag needed. Extra decimals are cut,
  not rounded, as those types do; `write:"rnd"` rounds them (decimal
  columns only). A column with more decimals than the type is a generator
  error. Other integer types
  with decimals inside are NOT recognised in a `decimal` column.
- `write` tag tokens (comma-separated): `trim` `trim_left` `trim_right`
  `upper` `lower` `truncate` `error_on_overflow` `rnd` `zero_to_null`
  `validate_date` `validate_time` `validate_json` `invalid_to_null`.
- Info JSON keys: `Table` (required), `Group`, `Indexes`, `ForeignKeys`,
  `ExtraColumns`, `Constraints`. Unknown keys and unknown tag tokens are
  generator errors, not silent skips.
- Rows are written with records only (next section). `GenericSave` and
  `BuildMap` were removed in v0.1.0: replace a hand-written `Save` method
  with a record.
- Schema creation order: for every model `BuildCreateTable` then
  `BuildIndexes`; then, on MySQL only, a second pass with
  `BuildAlterFKs` once every table exists. SQLite inlines its foreign
  keys in `CREATE TABLE`.
- `Query`/`QueryById` return ONE row as a map (int64 for integer
  columns, string for the rest, NULL coalesced to 0 or "").
- Limits: it creates, it does not migrate (`CREATE TABLE IF NOT
  EXISTS`); identifiers are not quoted; the Build* methods take a
  `DbType`, never a dialect string.

## API — records and recordsets

Generated with `-recordset`, two types per model; the behavior lives in
`dbh`:

```go
type RecUser struct { dbh.Record; Id dbh.AutoField[int64]; Name dbh.Field[string]; ... }
func (r *RecUser) Naked() *User                 // plain copy, no state
type RsUser struct { dbh.Recordset[RecUser] }
func (RsUser) Query(sqx dbh.SqlExecutor, fields, tail string, args ...any) (RsUser, error)
func (RsUser) GetEmpty(fields string) (RsUser, error) // empty, no query
func (rs *RsUser) AppendFrom(m *User) *RecUser  // a record filled from a struct
func (rs *RsUser) Naked() []*User               // every row, plain; never nil
func (rs *RsUser) GetNaked(pos int) *User       // one row; nil out of range

// Field[T]: Get Set(T) Original SetValue(any) error Value OriginalValue
//           IsNull IsLoaded IsChanged IsPrimaryKey IsAutoIncrement Name Meta
// AutoField[T]: the same without Set
// Record: Save(sqx) Refresh(sqx) error; Delete Undelete Discard Existing
//         IsNew IsChanged IsDeleted IsStale Field(name) Fields PrimaryKey
// Recordset[R]: Rows []*R; Count Get(pos) Append Discard
//         SaveAll(sqx) SaveAllNoRefresh(sqx) Refresh(sqx) Load(...) error
```

- `rs, err := RsUser{}.Query(db, "name, email", "WHERE active = ? ORDER BY
  name LIMIT ?", 1, 50)`; iterate `rs.Rows`. `fields`: comma-separated
  column names, empty or `*` = all; primary key always loaded; unknown
  name = error. `tail`: everything after the table name, `WHERE` keyword
  included, verbatim — external values go in `args`.
- `T` is the Go type of the model field. NULL needs a type that holds it
  (`*int64`, `sql.NullString`); a `string` reads NULL as `""` with
  `IsNull() == true`. Do not write through a pointer obtained with
  `Get()`: only `Set`/`SetValue` mark the field as changed.
- `Save`: INSERT when new, UPDATE of the changed fields, DELETE when
  marked, nothing otherwise. Validation failures are errors.
- An INSERT writes the columns of the recordset (`GetEmpty`/`Query`
  field list) plus any field changed with `Set`; the rest are left to the
  database (DEFAULT or NULL; a `not_null` one without default is an
  error). With `*` it writes every column, untouched ones as in an empty
  struct, so DEFAULTs do not apply. Bug up
  to v0.1.3: every INSERT wrote every column.
- To save a struct: `rs, err := RsUser{}.GetEmpty("name, email")`,
  `rs.AppendFrom(u)`, `rs.SaveAll(db)`. Auto-increment key set = UPDATE;
  `0` or `-1` = INSERT; both write the recordset columns only, the other
  values of the struct are dropped. With a key
  the application sets it is an INSERT unless `Existing()` is called. The
  new id is in the record, not in the struct.
- After `Save` the fields hold the written values (trimmed, truncated).
- A varchar or char that does not fit: `truncate` cuts, `error_on_overflow` fails;
  with neither the database decides (MySQL strict fails, SQLite stores it).
- `time.Time` fields are written as they read, without zone conversion:
  set them in UTC.
- Works with any primary key, composite included; `autoinc` columns are
  never written and get `LastInsertId`. No key = insert only. Changing
  the key of an existing row is an error.
- `SaveAll` is all or nothing (own transaction, or the one it is handed)
  and touches the records only on success. `SaveAllNoRefresh` batches the
  inserts, does not bring ids back and leaves every record stale: saving
  a stale record is an error until `Refresh`.
- `Refresh` with unsaved changes is an error: `Save` or `Discard` first.
- A record always comes from a recordset, which says its columns: `rs, err
  := RsUser{}.GetEmpty("name, email")`, `r := rs.Append()`, `r.Save(db)`.
  `NewRec<Struct>()` and `dbh.NewRecord` were removed in v0.1.4.
- Create records with `Append()` or `AppendFrom()`, never with a
  literal, and never copy one by value. A record does not marshal to
  JSON: use `Naked()`, of the record or of the whole recordset (since
  v0.1.1).

## The generator

```
dbh-table-meta [-dir .] [-meta file] [-list file] [-list-var AllMdls]
               [-recordset file] [-sql folder] [-dialects sqlite,mysql]
               [-group name]
```

- Each output is written only when its option is given; at least one of
  `-meta`, `-list`, `-recordset`, `-sql` is required.
- `-recordset` output calls `Meta()`: generate `-meta` too.
- `-meta`, `-list` and `-recordset` are relative to `-dir`; `-sql` to the
  current directory. SQL files are `<dialect>.sql`, or `<group>.<dialect>.sql`
  with `-group`.
- `-group` filters EVERY output (Go and SQL) by exact, case-sensitive
  match on `TableMeta.Group`; without it every model comes out. When
  generating Go per group, give each group its own Go output files
  and `-list-var`, and generate all groups — the package needs every
  `Meta()` to compile.
- The MySQL script has no foreign keys by design (applied last by the
  application).
- Same thing from Go: `tool.Run(tool.Options{...})` in
  `github.com/pablo-botella/dbh/tool` returns `*tool.Result{Models,
  Files}`.
- Typical wiring: `//go:generate dbh-table-meta -meta generated_meta.go
  -list generated_list.go -recordset generated_recordset.go` in a file of
  the model package.
