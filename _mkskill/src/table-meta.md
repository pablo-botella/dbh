---
mkskill:
  pos: 44
  in: readme
---

## TableMeta: a table described once

A `TableMeta` is a table as data: name, columns, indexes, foreign keys.
A model returns it from `Meta()`, and the schema, the queries and the
writes come out of that one description:

```go
meta := (&User_mdl{}).Meta()

// 1. the schema, for either dialect
meta.BuildCreateTable(dbh.SQLite)   // CREATE TABLE IF NOT EXISTS users (...)
meta.BuildIndexes(dbh.SQLite)       // []string of CREATE INDEX
meta.BuildAlterFKs(dbh.MySQL)       // []string of ALTER TABLE ... ADD CONSTRAINT

// 2. rows that know how to save themselves, every column cleaned on the way
rs, err := RsUser_mdl{}.Query(db, "name", "WHERE id_team = ?", 3)
rs.Get(0).Name.Set("Ann")
err = rs.SaveAll(db)

// 3. a row as a column→value map
row, err := meta.QueryById(db, 7)
```

You do not write the `Meta()` by hand: you tag the struct and the
generator (next section) writes it.

```go
//dbh:generate-table-meta-model User_mdl
type User_mdl struct {
	Id       int64  `sql:"bigint autoinc not_null pk" json:"id"`
	Id_team  int64  `sql:"bigint" write:"zero_to_null" json:"id_team"`
	Name     string `sql:"varchar(40) not_null unique" write:"trim,truncate" json:"name"`
	Country  string `sql:"varchar(2) default:'US'" write:"upper"`
	Born_on  string `sql:"date name:birth_date" write:"validate_date,invalid_to_null"`
}

func (m *User_mdl) Dbh_generate_table_meta_model_info() string {
	return `{
		"Table": "users",
		"Group": "accounts",
		"Indexes": [
			{"columns": [{"name": "id_team"}]},
			{"columns": [{"name": "country"}, {"name": "name"}], "unique": true}
		],
		"ForeignKeys": [
			{"columns": ["id_team"], "ref_table": "teams", "ref_columns": ["id"]}
		]
	}`
}
```

### Records and recordsets

With `-recordset`, the generator also writes two types per model:
`Rec<Struct>`, a row that knows how to save itself, and `Rs<Struct>`, a
list of them with a `Query` method. Your struct stays as it is.

```go
rs, err := RsUser_mdl{}.Query(db, "name, country", "WHERE id_team = ? ORDER BY name LIMIT ?", 3, 50)
if err != nil {
	return err
}
for _, r := range rs.Rows {
	fmt.Println(r.Id.Get(), r.Name.Get())
}

rs.Get(0).Name.Set("Ann")   // UPDATE users SET name = ? WHERE id = ?
rs.Get(1).Delete()          // DELETE FROM users WHERE id = ?
r := rs.Append()            // INSERT; the new id ends up in r.Id
r.Name.Set("Bob")

err = rs.SaveAll(db)        // nothing reaches the database until here
```

**The query.** `fields` is a comma-separated list of columns; empty or
`"*"` loads them all. The primary key is always loaded, and an unknown
name is an error. The last text is what follows the table name — `WHERE`,
`ORDER BY`, `LIMIT`, all optional — and goes into the statement as it is:
values from outside belong in the arguments, never inside it.

**A field** is a value and what is known about it. Its type is the one of
your struct, so a column that takes `NULL` is a `*int64` or a
`sql.NullString`.

| | |
|---|---|
| `Get()` `Set(v)` | read and write the value |
| `Original()` | the value before it was changed |
| `IsLoaded()` | it was asked for in the query, or has been saved |
| `IsNull()` | the column holds `NULL`, even if `Get()` gives `""` |
| `IsChanged()` | it was set and not saved yet |
| `SetValue(v)` | `Set` with conversion, for text from a form; returns an error |

An auto-increment column has no `Set`: the database gives it its value.

**A record** saves what is needed and nothing else.

- `Save(db)` inserts a new record, updates only the changed fields of an
  existing one, or deletes it if it is marked. So a
  row loaded with three columns out of twenty never damages the other
  seventeen. The `write` tags apply here, and a failed validation is an
  error.
- A new record is inserted with the columns of its recordset, plus any
  other field you `Set`. The rest are not in the statement: the database
  gives them their default, or `NULL`.
- `Delete()` and `Undelete()` only set and clear the mark. `Discard()`
  drops the unsaved changes.
- `Refresh(db)` reads that row again by its key.
- `Field("name")` and `Fields()` reach the fields without knowing the
  type; `PrimaryKey()` gives the ones of the key.
- `Naked()` returns a plain copy as your own struct — for a template or
  for JSON, which a record does not produce.
- After `Save`, the fields hold what was written: trimmed, truncated...
- It always comes from a recordset, which says what columns it works
  with. For a single new row, start with an empty one:

  ```go
  rs, err := RsUser_mdl{}.GetEmpty("name, country")
  // ...
  r := rs.Append()
  r.Name.Set("Bob")
  err = r.Save(db)
  ```

Any primary key works, composite included, not just `id`. Without a key
a row can be inserted, but updating or deleting it is an error. The key
of an existing row cannot be changed.

**A recordset** has `Rows`, `Count()`, `Get(pos)` (from 0, `nil` if out
of range), `Append()`, `Discard()` and:

- `Naked()` gives every row as your own struct, `[]*User_mdl`, ready for
  JSON or a template; `GetNaked(pos)` gives one, `nil` if out of range.
  Rows marked as deleted are included until they are saved.
- `SaveAll(db)` saves everything pending in one transaction, or in yours
  if you hand it one. If something fails, the records stay as they were:
  correct them and call it again.
- `SaveAllNoRefresh(db)` is faster with many inserts — several rows per
  statement — but the new ids do not come back. All the records are then
  *stale*: readable, and an error to save, so nothing goes in twice.
- `Refresh(db)` runs the same query again. With unsaved changes it is an
  error; save or `Discard()` first.

**Saving a struct.** A struct carries data; it does not save itself. Put
it into a recordset, which can start empty, without a query:

```go
rs, err := RsUser_mdl{}.GetEmpty("name, country")   // empty or "*" means every column
if err != nil {
	return err
}
for _, u := range users {                   // []*User_mdl, from a form, JSON...
	rs.AppendFrom(u)
}
err = rs.SaveAll(db)
```

With its auto-increment key set, a struct is an existing row, and it is
updated; without it (`0` or `-1`) it is a new one, and it is inserted.
Both write the columns of the recordset and only those: whatever else the
struct holds is left out. The new id is in the
record that `AppendFrom` returns, not in your struct. When the
application sets the key, the record cannot tell: it inserts, unless you
call `Existing()` on it.

If you save inside your own transaction and roll it back, the records do
not find out: load them again.

**Coming from v0.0.x.** `BuildMap` and `GenericSave` are gone. A `Save`
method written with them becomes a record: generate with `-recordset`,
and save with the records of a `Query`, with `GetEmpty` and `Append`, or with
`GetEmpty` and `AppendFrom` if you already have the struct filled in.

### The `sql` tag

Space-separated tokens. A field without the tag is not a column.

| Token | Meaning |
|---|---|
| `bigint` `int` `tinyint` `text` `date` `timestamp` `json` | the column type |
| `varchar(N)` `char(N)` | text of up to N characters; `char` is the fixed-size one (up to 255) |
| `decimal(N,D)` | exact number: N digits in all, D of them after the point; no spaces inside |
| `pk` | primary key |
| `autoinc` | auto-increment |
| `not_null` | NOT NULL |
| `unique` | UNIQUE |
| `default:X` | `DEFAULT X`, verbatim (no spaces in X) |
| `name:X` | column name; the default is the field name in lower case |

A field of type `dbh.Ignore` is a schema-only column: it is created with
the table, and records and queries skip it.

**Decimals.** The field is a `float64`, or a `string` to keep the exact
digits. It is written as plain text with its D decimals (`1234567.80`),
rounded if it has more; a number that does not fit is always an error. A
`float64` holds about 15 digits: enough to read and save a price, but
sums can drift by a cent. SQLite has no exact decimals: it stores them as
floating point, whatever the type in Go.

For exact sums, use the integer types of
[fixed64](https://github.com/pablo-botella/fixed64), `Money64` and
`Percent64`. The column says how they are stored: `14.50` is `14.50` in a
`decimal(10,2)` and `145000`, the integer inside, in a `bigint`. The
generator recognises them; dbh itself does not depend on that package.
These types cut the decimals that do not fit instead of rounding, and so
does dbh with them: `14.5678` goes into a `decimal(10,2)` as `14.56`, what
`String(2)` shows. With `write:"rnd"` the column rounds: `14.57`, what
`StringRnd(2)` shows. A column with more decimals than its type is an
error of the generator.

```go
Price fixed64.Money64 `sql:"decimal(10,2)"`               // 14.5678 → 14.56
Total fixed64.Money64 `sql:"decimal(10,2)" write:"rnd"`   // 14.5678 → 14.57
```

**Fixed-size text.** dbh does not pad a `char(N)`; MySQL does it inside,
and drops the spaces at the end when it is read.

### The `write` tag

Comma-separated transforms, applied to the value before it is written
(when a record is saved, through `GetSafeWriteValue`):

| Token | Meaning |
|---|---|
| `trim` `trim_left` `trim_right` | strip white space |
| `upper` `lower` | change case |
| `truncate` | cut a varchar or char longer than N |
| `error_on_overflow` | refuse a varchar or char longer than N; without either, the database decides: MySQL normally refuses it, SQLite stores it whole |
| `rnd` | on a decimal column held in a fixed64 type, round instead of cutting; `float64` and `string` always round |
| `zero_to_null` | write NULL for `0` or the empty string |
| `validate_date` | must be `YYYY-MM-DD` |
| `validate_time` | must be RFC 3339 |
| `validate_json` | must be valid JSON |
| `invalid_to_null` | a failed validation writes NULL instead of failing |

### The info JSON

What the tags cannot say goes in the JSON string literal returned by
`Dbh_generate_table_meta_model_info()`. An unknown key is an error.

| Key | Meaning |
|---|---|
| `Table` | table name — required |
| `Group` | a free label for the table; see below |
| `Indexes` | `[{"columns": [{"name": "c"}], "unique": false}]` |
| `ForeignKeys` | `[{"columns": ["c"], "ref_table": "t", "ref_columns": ["id"]}]` |
| `ExtraColumns` | columns with no struct field: `[{"name": "c", "type": "text", "after": "other", "not_null": false, "unique": false, "default": ""}]` |
| `Constraints` | a list of strings, carried into `TableMeta.Constraints`; the `Build*` methods do not emit it |

### Groups

`Group` is a label you choose — `"system"`, `"accounts"`, anything. dbh
gives it no meaning: it stores it in `TableMeta.Group`, and the generator
can filter by it. Use it to create some tables before the rest, or to
generate them apart:

```go
for _, m := range AllMdls {
	if m.Meta().Group != "system" {
		continue
	}
	// create this one now
}
```

### What the DDL looks like

| | SQLite | MySQL |
|---|---|---|
| Types | `INTEGER`, `NUMERIC` (decimals) and `TEXT` only | `BIGINT`, `INT`, `TINYINT`, `DECIMAL(N,D)`, `VARCHAR(N)`, `CHAR(N)`, `TEXT`, `DATE`, `TIMESTAMP NULL`, `JSON` |
| Auto-increment | `PRIMARY KEY AUTOINCREMENT` on the column | `NOT NULL AUTO_INCREMENT` plus a `PRIMARY KEY (...)` line |
| Foreign keys | inside `CREATE TABLE` | apart, from `BuildAlterFKs` |
| Indexes | `CREATE INDEX IF NOT EXISTS` | `CREATE INDEX` |
| Table options | none | `ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci` |

SQLite cannot add a foreign key to an existing table, so there they are
inlined. On MySQL, create every table first and apply `BuildAlterFKs`
last: the creation order stops mattering.

### Limits worth knowing

- **It creates, it does not migrate.** `CREATE TABLE IF NOT EXISTS`
  leaves an existing table as it is.
- **Names are not quoted.** A table or column named like a reserved word
  breaks the statement.
- **A `default:X` acts only on columns left out of the INSERT.** A column
  of the recordset that you did not set goes in as an empty value of its
  type; to get the default, leave it out of the list of fields.
- **Times are stored as they read**, with no zone conversion. With
  `time.Time` fields, set them in UTC (`time.Now().UTC()`).
- **One table per query.** `Query` and `QueryById` return one row as a
  map, and a recordset lists the rows of its own table; joins and
  aggregates stay hand-written.
