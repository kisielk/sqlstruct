// Copyright 2012 Kamil Kisiel. All rights reserved.
// Use of this source code is governed by the MIT
// license which can be found in the LICENSE file.
package sqlstruct

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"
)

type EmbeddedType struct {
	FieldE string `sql:"field_e"`
}

type testType struct {
	FieldA  string `sql:"field_a"`
	FieldB  string `sql:"-"`       // Ignored
	FieldC  string `sql:"field_C"` // Different letter case
	Field_D string // Field name is used
	EmbeddedType
}

type testType2 struct {
	FieldA   string `sql:"field_a"`
	FieldSec string `sql:"field_sec"`
}

// testRows is a mock version of sql.Rows which can only scan strings
type testRows struct {
	columns []string
	values  []interface{}
}

func (r testRows) Scan(dest ...interface{}) error {
	for i := range r.values {
		v := reflect.ValueOf(dest[i])
		if v.Kind() != reflect.Ptr {
			panic("Not a pointer!")
		}

		switch dest[i].(type) {
		case *string:
			*(dest[i].(*string)) = r.values[i].(string)
		default:
			// Do nothing. We assume the tests only use strings here
		}
	}
	return nil
}

func (r testRows) Columns() ([]string, error) {
	return r.columns, nil
}

func (r *testRows) addValue(c string, v interface{}) {
	r.columns = append(r.columns, c)
	r.values = append(r.values, v)
}

func TestColumns(t *testing.T) {
	var v testType
	e := "field_a, field_c, field_d, field_e"
	c := Columns(v)

	if c != e {
		t.Errorf("expected %q got %q", e, c)
	}
}

func TestColumnsAliased(t *testing.T) {
	var t1 testType
	var t2 testType2

	expected := "t1.field_a AS t1_field_a, t1.field_c AS t1_field_c, "
	expected += "t1.field_d AS t1_field_d, t1.field_e AS t1_field_e"
	actual := ColumnsAliased(t1, "t1")

	if expected != actual {
		t.Errorf("Expected %q got %q", expected, actual)
	}

	expected = "t2.field_a AS t2_field_a, t2.field_sec AS t2_field_sec"
	actual = ColumnsAliased(t2, "t2")

	if expected != actual {
		t.Errorf("Expected %q got %q", expected, actual)
	}
}

func TestScan(t *testing.T) {
	rows := testRows{}
	rows.addValue("field_a", "a")
	rows.addValue("field_b", "b")
	rows.addValue("field_c", "c")
	rows.addValue("field_d", "d")
	rows.addValue("field_e", "e")

	e := testType{"a", "", "c", "d", EmbeddedType{"e"}}

	var r testType
	err := Scan(&r, rows)
	if err != nil {
		t.Errorf("unexpected error: %s", err)
	}

	if r != e {
		t.Errorf("expected %q got %q", e, r)
	}
}

func TestScanAliased(t *testing.T) {
	rows := testRows{}
	rows.addValue("t1_field_a", "a")
	rows.addValue("t1_field_b", "b")
	rows.addValue("t1_field_c", "c")
	rows.addValue("t1_field_d", "d")
	rows.addValue("t1_field_e", "e")
	rows.addValue("t2_field_a", "a2")
	rows.addValue("t2_field_sec", "sec")

	expected := testType{"a", "", "c", "d", EmbeddedType{"e"}}
	var actual testType
	err := ScanAliased(&actual, rows, "t1")
	if err != nil {
		t.Errorf("unexpected error: %s", err)
	}

	if expected != actual {
		t.Errorf("expected %q got %q", expected, actual)
	}

	expected2 := testType2{"a2", "sec"}
	var actual2 testType2

	err = ScanAliased(&actual2, rows, "t2")
	if err != nil {
		t.Errorf("unexpected error: %s", err)
	}

	if expected2 != actual2 {
		t.Errorf("expected %q got %q", expected2, actual2)
	}
}

// Exercise database/sql itself: testRows does not enforce RawBytes lifetimes.
func TestScanAliasedSQLRows(t *testing.T) {
	db, err := sql.Open("sqlstruct_scan_aliased", "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query("SELECT u_name, a_city")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("expected one row, error: %v", rows.Err())
	}

	var user struct{ Name string }
	var address struct{ City string }
	if err := ScanAliased(&user, rows, "u"); err != nil {
		t.Fatal(err)
	}
	if err := ScanAliased(&address, rows, "a"); err != nil {
		t.Fatalf("scanning another alias from the same row: %v", err)
	}
	if user.Name != "Alice" || address.City != "Paris" {
		t.Fatalf("unexpected values: %q, %q", user.Name, address.City)
	}
	if rows.Next() {
		t.Fatal("unexpected second row")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func init() {
	sql.Register("sqlstruct_scan_aliased", scanAliasedTestDriver{})
}

type scanAliasedTestDriver struct{}

func (scanAliasedTestDriver) Open(string) (driver.Conn, error) {
	return scanAliasedTestConn{}, nil
}

type scanAliasedTestConn struct{}

func (scanAliasedTestConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected call to Prepare")
}
func (scanAliasedTestConn) Close() error { return nil }
func (scanAliasedTestConn) Begin() (driver.Tx, error) {
	return nil, errors.New("unexpected call to Begin")
}
func (scanAliasedTestConn) Query(string, []driver.Value) (driver.Rows, error) {
	return &scanAliasedTestRows{}, nil
}

type scanAliasedTestRows struct{ done bool }

func (*scanAliasedTestRows) Columns() []string { return []string{"u_name", "a_city"} }
func (*scanAliasedTestRows) Close() error      { return nil }
func (r *scanAliasedTestRows) Next(values []driver.Value) error {
	if r.done {
		return io.EOF
	}
	values[0], values[1] = []byte("Alice"), []byte("Paris")
	r.done = true
	return nil
}

func TestToSnakeCase(t *testing.T) {
	var s string
	s = ToSnakeCase("FirstName")
	if "first_name" != s {
		t.Errorf("expected first_name got %q", s)
	}

	s = ToSnakeCase("First")
	if "first" != s {
		t.Errorf("expected first got %q", s)
	}

	s = ToSnakeCase("firstName")
	if "first_name" != s {
		t.Errorf("expected first_name got %q", s)
	}
}

func TestScanAliasedOnlyStripsPrefix(t *testing.T) {
	rows := testRows{}
	rows.addValue("r_name", "example")
	rows.addValue("r_order_id", "42")
	rows.addValue("order_id", "other") // Contains "r_" but not as a prefix

	var dest struct {
		Name    string
		OrderID string `sql:"order_id"`
		Mangled string `sql:"ordeid"` // "order_id" with "r_" removed
	}
	if err := ScanAliased(&dest, rows, "r"); err != nil {
		t.Fatal(err)
	}
	if dest.Name != "example" || dest.OrderID != "42" || dest.Mangled != "" {
		t.Errorf("unexpected result: %+v", dest)
	}
}

// valueRows is a single row result that assigns values like sql.Rows would for
// destinations that are either a sql.Scanner or have the same type as the value.
type valueRows struct {
	columns []string
	values  []interface{}
}

func (r valueRows) Columns() ([]string, error) { return r.columns, nil }

func (r valueRows) Scan(dest ...interface{}) error {
	for i, d := range dest {
		if s, ok := d.(sql.Scanner); ok {
			if err := s.Scan(r.values[i]); err != nil {
				return err
			}
			continue
		}
		reflect.ValueOf(d).Elem().Set(reflect.ValueOf(r.values[i]))
	}
	return nil
}

func TestScanNameMapperCase(t *testing.T) {
	defer func(m func(string) string) { NameMapper = m }(NameMapper)

	// Field info is cached per type, so every case needs a type of its own.
	type upper struct{ UserID string }
	type identity struct{ UserID string }
	type identityFolded struct{ UserID string }
	type snake struct{ UserID string }
	type lower struct{ UserID string }

	tests := []struct {
		name   string
		mapper func(string) string
		dest   interface{}
		column string
	}{
		{"upper", strings.ToUpper, &upper{}, "USERID"},
		{"identity", func(s string) string { return s }, &identity{}, "UserID"},
		{"identity, other case", func(s string) string { return s }, &identityFolded{}, "userid"},
		{"snake case, upper column", ToSnakeCase, &snake{}, "USER_ID"},
		{"default, upper column", strings.ToLower, &lower{}, "USERID"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			NameMapper = tt.mapper
			rows := valueRows{[]string{tt.column}, []interface{}{"x"}}
			if err := Scan(tt.dest, rows); err != nil {
				t.Fatal(err)
			}
			if got := reflect.ValueOf(tt.dest).Elem().Field(0).String(); got != "x" {
				t.Errorf("column %q was not scanned: got %q", tt.column, got)
			}
		})
	}
}

func TestScanPrefersExactCase(t *testing.T) {
	defer func(m func(string) string) { NameMapper = m }(NameMapper)
	NameMapper = func(s string) string { return s }

	var dest struct {
		Lower string `sql:"name"`
		Upper string `sql:"NAME"`
	}
	rows := valueRows{[]string{"NAME", "name"}, []interface{}{"upper", "lower"}}
	if err := Scan(&dest, rows); err != nil {
		t.Fatal(err)
	}
	if dest.Lower != "lower" || dest.Upper != "upper" {
		t.Errorf("unexpected result: %+v", dest)
	}
}

func TestEmbeddedValueTypes(t *testing.T) {
	type dest struct {
		ID string
		time.Time
		sql.NullString `sql:"note"`
	}

	if got, want := Columns(dest{}), "id, note, time"; got != want {
		t.Errorf("Columns: expected %q got %q", want, got)
	}

	now := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	var d dest
	rows := valueRows{[]string{"id", "time", "note"}, []interface{}{"1", now, "hi"}}
	if err := Scan(&d, rows); err != nil {
		t.Fatal(err)
	}
	want := dest{"1", now, sql.NullString{String: "hi", Valid: true}}
	if d != want {
		t.Errorf("expected %+v got %+v", want, d)
	}
}

type Inner struct{ Name string }

type Middle struct{ Inner }

func TestOuterFieldShadowsEmbedded(t *testing.T) {
	type before struct {
		Name string
		Inner
	}
	type after struct {
		Inner
		Name string
	}
	type deep struct {
		Inner
		Middle
	}
	rows := valueRows{[]string{"name"}, []interface{}{"x"}}

	var b before
	if err := Scan(&b, rows); err != nil {
		t.Fatal(err)
	}
	if b.Name != "x" || b.Inner.Name != "" {
		t.Errorf("outer field declared first: got %+v", b)
	}

	var a after
	if err := Scan(&a, rows); err != nil {
		t.Fatal(err)
	}
	if a.Name != "x" || a.Inner.Name != "" {
		t.Errorf("outer field declared last: got %+v", a)
	}

	var d deep
	if err := Scan(&d, rows); err != nil {
		t.Fatal(err)
	}
	if d.Inner.Name != "x" || d.Middle.Name != "" {
		t.Errorf("shallower embedded field: got %+v", d)
	}
}

func TestTagNameChange(t *testing.T) {
	defer func(n string) { TagName = n }(TagName)

	type dest struct {
		A string `sql:"a_sql" db:"a_db"`
	}
	for _, tt := range []struct{ tag, want string }{
		{"sql", "a_sql"}, {"db", "a_db"}, {"sql", "a_sql"},
	} {
		TagName = tt.tag
		if got := Columns(dest{}); got != tt.want {
			t.Errorf("TagName %q: expected %q got %q", tt.tag, tt.want, got)
		}
	}
}

func TestScanAliasedPrefix(t *testing.T) {
	type dest struct {
		Name string `sql:"name"`
	}
	tests := []struct {
		name    string
		alias   string
		columns []string
		want    string
	}{
		{"same case", "u", []string{"u_name"}, "0"},
		{"upper case column", "u", []string{"U_NAME"}, "0"},
		{"upper case alias", "U", []string{"u_name"}, "0"},
		{"no prefix", "u", []string{"name"}, ""},
		{"no prefix after match", "u", []string{"u_name", "name"}, "0"},
		{"no prefix before match", "u", []string{"name", "u_name"}, "1"},
		{"other prefix", "u", []string{"a_name", "u_name"}, "1"},
		{"column shorter than prefix", "user", []string{"id", "user_name"}, "1"},
		{"column equal to prefix", "u", []string{"u_", "u_name"}, "1"},
		{"empty alias", "", []string{"name"}, "0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The value of each column is its position
			var rows valueRows
			for i, c := range tt.columns {
				rows.columns = append(rows.columns, c)
				rows.values = append(rows.values, string(rune('0'+i)))
			}
			var d dest
			if err := ScanAliased(&d, rows, tt.alias); err != nil {
				t.Fatal(err)
			}
			if d.Name != tt.want {
				t.Errorf("columns %q with alias %q: expected %q got %q", tt.columns, tt.alias, tt.want, d.Name)
			}
		})
	}
}
