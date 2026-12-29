// Copyright 2012 Kamil Kisiel. All rights reserved.
// Use of this source code is governed by the MIT
// license which can be found in the LICENSE file.

/*
Package sqlstruct provides some convenience functions for using structs with
the Go standard library's database/sql package.

The package matches struct field names to SQL query column names. A field can
also specify a matching column with "sql" tag, if it's different from field
name.  Unexported fields or fields marked with `sql:"-"` are ignored, just like
with "encoding/json" package.

For example:

    type T struct {
        F1 string
        F2 string `sql:"field2"`
        F3 string `sql:"-"`
    }

    rows, err := db.Query(fmt.Sprintf("SELECT %s FROM tablename", sqlstruct.Columns(T{})))
    ...

    for rows.Next() {
    	var t T
        err = sqlstruct.Scan(&t, rows)
        ...
    }

    err = rows.Err() // get any errors encountered during iteration

The fields of embedded structs are treated as if they were part of the outer struct,
except for time.Time and types implementing sql.Scanner, which map to a single column. For
example:

    type Audit struct {
        CreatedBy string `sql:"created_by"`
        UpdatedBy string `sql:"updated_by"`
    }

    type Post struct {
        Id int `sql:"id"`
        Audit
        sql.NullString `sql:"subtitle"`
    }

    sqlstruct.Columns(Post{}) // "created_by, id, subtitle, updated_by"

Aliased tables in a SQL statement may be scanned into a specific structure identified
by the same alias, using the ColumnsAliased and ScanAliased functions:

    type User struct {
        Id int `sql:"id"`
        Username string `sql:"username"`
        Email string `sql:"address"`
        Name string `sql:"name"`
        HomeAddress *Address `sql:"-"`
    }

    type Address struct {
        Id int `sql:"id"`
        City string `sql:"city"`
        Street string `sql:"address"`
    }

    ...

    var user User
    var address Address
    sql := `
    SELECT %s, %s FROM users AS u
    INNER JOIN address AS a ON a.id = u.address_id
    WHERE u.username = ?
    `
    sql = fmt.Sprintf(sql, sqlstruct.ColumnsAliased(*user, "u"), sqlstruct.ColumnsAliased(*address, "a"))
    rows, err := db.Query(sql, "gedi")
    if err != nil {
        log.Fatal(err)
    }
    defer rows.Close()
    if rows.Next() {
        err = sqlstruct.ScanAliased(&user, rows, "u")
        if err != nil {
            log.Fatal(err)
        }
        err = sqlstruct.ScanAliased(&address, rows, "a")
        if err != nil {
            log.Fatal(err)
        }
        user.HomeAddress = address
    }
    fmt.Printf("%+v", *user)
    // output: "{Id:1 Username:gedi Email:gediminas.morkevicius@gmail.com Name:Gedas HomeAddress:0xc21001f570}"
    fmt.Printf("%+v", *user.HomeAddress)
    // output: "{Id:2 City:Vilnius Street:Plento 34}"

*/
package sqlstruct

import (
	"bytes"
	"database/sql"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"
)

// NameMapper is the function used to convert struct fields which do not have sql tags
// into database column names.
//
// The default mapper converts field names to lower case. If instead you would prefer
// field names converted to snake case, simply assign sqlstruct.ToSnakeCase to the variable:
//
//		sqlstruct.NameMapper = sqlstruct.ToSnakeCase
//
// Alternatively for a custom mapping, any func(string) string can be used instead.
//
// The mapping of a struct type is cached the first time it is used, so NameMapper should
// be set before calling any other functions in this package.
var NameMapper func(string) string = strings.ToLower

// A cache of fieldInfos to save reflecting every time. Inspried by encoding/xml
var finfos map[finfoKey]fieldInfo
var finfoLock sync.RWMutex

// TagName is the name of the tag to use on struct fields
var TagName = "sql"

// finfoKey identifies a cached fieldInfo. The tag name is included because the same type
// maps to different columns depending on the value of TagName.
type finfoKey struct {
	typ     reflect.Type
	tagName string
}

// fieldInfo describes how columns map to the fields of a struct
type fieldInfo struct {
	// indices maps column names to field indices
	indices map[string][]int
	// lower is the same as indices but with lower case column names
	lower map[string][]int
}

// lookup returns the index of the field for the named column. An exact match is preferred,
// otherwise case is ignored since databases differ in the case of the names they return.
func (fi fieldInfo) lookup(column string) ([]int, bool) {
	if idx, ok := fi.indices[column]; ok {
		return idx, true
	}
	idx, ok := fi.lower[strings.ToLower(column)]
	return idx, ok
}

// names returns the sorted column names
func (fi fieldInfo) names() []string {
	names := make([]string, 0, len(fi.indices))
	for name := range fi.indices {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func init() {
	finfos = make(map[finfoKey]fieldInfo)
}

var (
	scannerType = reflect.TypeOf((*sql.Scanner)(nil)).Elem()
	timeType    = reflect.TypeOf(time.Time{})
)

// isValueType reports whether typ is a struct which holds the value of a single column,
// such as time.Time or sql.NullString, rather than a collection of fields.
func isValueType(typ reflect.Type) bool {
	return typ == timeType || reflect.PtrTo(typ).Implements(scannerType)
}

// Rows defines the interface of types that are scannable with the Scan function.
// It is implemented by the sql.Rows type from the standard library
type Rows interface {
	Scan(...interface{}) error
	Columns() ([]string, error)
}

// discardColumn implements sql.Scanner without retaining the column value.
type discardColumn struct{}

func (*discardColumn) Scan(interface{}) error { return nil }

// getFieldInfo creates a fieldInfo for the provided type. Fields that are not tagged
// with the "sql" tag and unexported fields are not included.
//
// If multiple fields map to the same column the least nested one is used, like when
// selecting fields in Go. Among equally nested fields the last one is used.
func getFieldInfo(typ reflect.Type) fieldInfo {
	key := finfoKey{typ, TagName}

	finfoLock.RLock()
	finfo, ok := finfos[key]
	finfoLock.RUnlock()
	if ok {
		return finfo
	}

	indices := make(map[string][]int)
	add := func(name string, idx []int) {
		if prev, ok := indices[name]; !ok || len(idx) <= len(prev) {
			indices[name] = idx
		}
	}

	n := typ.NumField()
	for i := 0; i < n; i++ {
		f := typ.Field(i)
		tag := f.Tag.Get(key.tagName)

		// Skip unexported fields or fields marked with "-"
		if f.PkgPath != "" || tag == "-" {
			continue
		}

		// Handle embedded structs
		if f.Anonymous && f.Type.Kind() == reflect.Struct && !isValueType(f.Type) {
			for k, v := range getFieldInfo(f.Type).indices {
				add(k, append([]int{i}, v...))
			}
			continue
		}

		// Use field name for untagged fields
		if tag == "" {
			tag = f.Name
		}
		tag = NameMapper(tag)

		add(tag, []int{i})
	}

	finfo = fieldInfo{indices: indices, lower: make(map[string][]int, len(indices))}
	// If names differ only by case the last one wins, which is the most lower case one
	// since upper case letters sort first.
	for _, name := range finfo.names() {
		finfo.lower[strings.ToLower(name)] = indices[name]
	}

	finfoLock.Lock()
	finfos[key] = finfo
	finfoLock.Unlock()

	return finfo
}

// Scan scans the next row from rows in to a struct pointed to by dest. The struct type
// should have exported fields tagged with the "sql" tag. Columns from row which are not
// mapped to any struct fields are ignored. Struct fields which have no matching column
// in the result set are left unchanged.
func Scan(dest interface{}, rows Rows) error {
	return doScan(dest, rows, "")
}

// ScanAliased works like scan, except that it expects the results in the query to be
// prefixed by the given alias.
//
// For example, if scanning to a field named "name" with an alias of "user" it will
// expect to find the result in a column named "user_name". The case of the prefix is
// ignored, and so are any columns without it.
//
// See ColumnsAliased for a convenient way to generate these queries.
func ScanAliased(dest interface{}, rows Rows, alias string) error {
	return doScan(dest, rows, alias)
}

// Columns returns a string containing a sorted, comma-separated list of column names as
// defined by the type s. s must be a struct that has exported fields tagged with the "sql" tag.
func Columns(s interface{}) string {
	return strings.Join(cols(s), ", ")
}

// ColumnsAliased works like Columns except it prefixes the resulting column name with the
// given alias.
//
// For each field in the given struct it will generate a statement like:
//    alias.field AS alias_field
//
// It is intended to be used in conjunction with the ScanAliased function.
func ColumnsAliased(s interface{}, alias string) string {
	names := cols(s)
	aliased := make([]string, 0, len(names))
	for _, n := range names {
		aliased = append(aliased, alias+"."+n+" AS "+alias+"_"+n)
	}
	return strings.Join(aliased, ", ")
}

func cols(s interface{}) []string {
	return getFieldInfo(reflect.TypeOf(s)).names()
}

func doScan(dest interface{}, rows Rows, alias string) error {
	destv := reflect.ValueOf(dest)
	typ := destv.Type()

	if typ.Kind() != reflect.Ptr || typ.Elem().Kind() != reflect.Struct {
		panic(fmt.Errorf("dest must be pointer to struct; got %T", destv))
	}
	fieldInfo := getFieldInfo(typ.Elem())

	elem := destv.Elem()
	var values []interface{}

	cols, err := rows.Columns()
	if err != nil {
		return err
	}

	for _, name := range cols {
		var idx []int
		name, ok := trimAlias(name, alias)
		if ok {
			idx, ok = fieldInfo.lookup(name)
		}
		var v interface{}
		if !ok {
			// There is no field mapped to this column so we discard it
			v = &discardColumn{}
		} else {
			v = elem.FieldByIndex(idx).Addr().Interface()
		}
		values = append(values, v)
	}

	return rows.Scan(values...)
}

// trimAlias removes the prefix for the given alias from a column name, ignoring case since
// some databases return upper case names. It returns false if the column doesn't have the
// prefix, meaning that it doesn't belong to the alias.
func trimAlias(column, alias string) (string, bool) {
	if alias == "" {
		return column, true
	}
	n := len(alias) + len("_")
	if len(column) < n || !strings.EqualFold(column[:n], alias+"_") {
		return "", false
	}
	return column[n:], true
}

// ToSnakeCase converts a string to snake case, words separated with underscores.
// It's intended to be used with NameMapper to map struct field names to snake case database fields.
func ToSnakeCase(src string) string {
	thisUpper := false
	prevUpper := false

	buf := bytes.NewBufferString("")
	for i, v := range src {
		if v >= 'A' && v <= 'Z' {
			thisUpper = true
		} else {
			thisUpper = false
		}
		if i > 0 && thisUpper && !prevUpper {
			buf.WriteRune('_')
		}
		prevUpper = thisUpper
		buf.WriteRune(v)
	}
	return strings.ToLower(buf.String())
}
