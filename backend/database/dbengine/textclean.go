package dbengine

import (
	"database/sql"
	"database/sql/driver"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// Replacement is what CleanText puts in place of a NUL and of each run of
// bytes that are not valid UTF-8: U+001A, the substitute control character.
// It is one byte, so a cleaned value is never longer than the value it came
// from and every byte length the application checked before the write still
// holds when the value is read back (U+FFFD takes three bytes and would push
// a value checked at 255 bytes over its limit, which panics in the vo Must
// readers).
//
// The cost of a control character: it is invisible in the UI, in pages and
// in mail, so "caf\xe9" shows as "caf". And a stored raw JSON body (a JSON
// form submit is stored as it came) that held invalid bytes inside a string
// is no longer valid JSON on postgres, as JSON refuses a raw control
// character inside a string. Nothing parses a stored raw body today; code
// that parses event data must accept text that is not valid JSON. Admin
// imports refuse such text on postgres instead, see IsCleanText.
const Replacement = "\x1a"

// CleanText returns s as postgres can store it in a text column. Postgres
// refuses a NUL and bytes that are not valid UTF-8, sqlite keeps them. Each
// NUL and each run of invalid bytes becomes one Replacement, valid UTF-8 is
// kept as is. A clean s is returned unchanged. The postgres dialector cleans
// every bound text value with it, writes and lookups alike, so a value finds
// the row it was written to.
func CleanText(s string) string {
	cleaned, _ := cleanString(s)
	return cleaned
}

// IsCleanText reports whether postgres stores s as it is: valid UTF-8 with
// no NUL. Admin imports check their text with it on postgres and refuse a
// file that fails, so the operator saves it as UTF-8 instead of getting
// content with Replacement in it.
func IsCleanText(s string) bool {
	return utf8.ValidString(s) && strings.IndexByte(s, 0) < 0
}

// cleanString returns the cleaned s and whether it differs from s
func cleanString(s string) (string, bool) {
	if IsCleanText(s) {
		return s, false
	}
	cleaned := strings.ToValidUTF8(s, Replacement)
	cleaned = strings.ReplaceAll(cleaned, "\x00", Replacement)
	return cleaned, true
}

// CleanValue returns a bound value with its text cleaned by CleanText and
// whether it changed. It cleans a string or a type based on string, a non
// nil *string (a new pointer, the pointed value is not changed), a valid
// sql.NullString, the elements of an ArrayParam (a new array) and any other
// driver.Valuer whose value is a string. Everything else, []byte included,
// is returned as it is.
func CleanValue(v any) (any, bool) {
	switch x := v.(type) {
	case nil, []byte, bool, int, int64, uuid.UUID, *uuid.UUID, uuid.NullUUID:
		return v, false
	case string:
		return cleanString(x)
	case *string:
		if x == nil {
			return v, false
		}
		if c, changed := cleanString(*x); changed {
			return &c, true
		}
		return v, false
	case sql.NullString:
		if !x.Valid {
			return v, false
		}
		if c, changed := cleanString(x.String); changed {
			return sql.NullString{String: c, Valid: true}, true
		}
		return v, false
	case ArrayParam:
		return cleanArray(x)
	case driver.Valuer:
		return cleanValuer(x)
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.String {
		if c, changed := cleanString(rv.String()); changed {
			return reflect.ValueOf(c).Convert(rv.Type()).Interface(), true
		}
	}
	return v, false
}

// cleanArray returns a copy of the array with its elements cleaned when one
// of them changes
func cleanArray(a ArrayParam) (any, bool) {
	var out pgtype.FlatArray[any]
	for i, e := range a.FlatArray {
		c, changed := CleanValue(e)
		if !changed {
			continue
		}
		if out == nil {
			out = make(pgtype.FlatArray[any], len(a.FlatArray))
			copy(out, a.FlatArray)
		}
		out[i] = c
	}
	if out == nil {
		return a, false
	}
	return ArrayParam{FlatArray: out}, true
}

// cleanValuer returns the cleaned string value of v when it has one that is
// not clean. A nil pointer is left to the driver, as NewArrayParam does.
func cleanValuer(v driver.Valuer) (any, bool) {
	if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer && rv.IsNil() {
		return v, false
	}
	value, err := v.Value()
	if err != nil {
		return v, false
	}
	s, ok := value.(string)
	if !ok {
		return v, false
	}
	if c, changed := cleanString(s); changed {
		return c, true
	}
	return v, false
}

// sameVar reports whether a and b are the same bound value: the same text,
// the same pointer or the same array. BindVarTo only swaps the last bound
// value when it is the value gorm passed, so a change in gorm can not make
// it swap another one.
func sameVar(a, b any) bool {
	ra, rb := reflect.ValueOf(a), reflect.ValueOf(b)
	if !ra.IsValid() || !rb.IsValid() || ra.Type() != rb.Type() {
		return false
	}
	switch ra.Kind() {
	case reflect.String:
		return ra.String() == rb.String()
	case reflect.Pointer:
		return ra.Pointer() == rb.Pointer()
	}
	if x, ok := a.(ArrayParam); ok {
		y := b.(ArrayParam)
		return len(x.FlatArray) == len(y.FlatArray) &&
			(len(x.FlatArray) == 0 || &x.FlatArray[0] == &y.FlatArray[0])
	}
	if !ra.Type().Comparable() {
		return false
	}
	return comparesEqual(a, b)
}

// comparesEqual is a == b, false when the compare panics on a value inside
// that can not be compared
func comparesEqual(a, b any) (equal bool) {
	defer func() {
		if recover() != nil {
			equal = false
		}
	}()
	return a == b
}
