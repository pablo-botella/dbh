module github.com/pablo-botella/dbh

go 1.26

// Early versions, superseded by v0.1.0.
retract [v0.0.1, v0.0.5]

// Bug: an INSERT also wrote the columns left out of the recordset.
retract [v0.1.0, v0.1.3]
