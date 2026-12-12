package node

import (
	"database/sql/driver"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

const (
	microsPerSecond = 1_000_000
	secondsPerHour  = 3600
	secondsPerMin   = 60
)

// postgresValue converts a value pgx decoded into the JSON-friendly value a
// result reports: UUIDs and numerics as strings, times as RFC 3339, bytea as
// base64, json and jsonb as their decoded value, arrays element by element and
// NULL as nil. It builds only []any and map[string]any, so a JSONPath walks the
// result without a JSON round trip that would turn a bigint into a float.
func postgresValue(value any) any {
	switch typed := value.(type) {
	case nil, bool, string, int64, int32, int16, int8, int:
		return typed
	case uint32:
		return int64(typed)
	case uint64:
		if typed > math.MaxInt64 {
			return strconv.FormatUint(typed, 10)
		}
		return int64(typed)
	case float32:
		return jsonFloat(float64(typed))
	case float64:
		return jsonFloat(typed)
	case [16]byte:
		return uuid.UUID(typed).String()
	case time.Time:
		return typed.UTC().Format(time.RFC3339Nano)
	case []byte:
		return base64.StdEncoding.EncodeToString(typed)
	case pgtype.Numeric:
		return numericText(typed)
	case pgtype.Interval:
		return map[string]any{
			"months":       int64(typed.Months),
			"days":         int64(typed.Days),
			"microseconds": typed.Microseconds,
		}
	case pgtype.Time:
		return timeOfDay(typed.Microseconds)
	case []any:
		items := make([]any, len(typed))
		for i, item := range typed {
			items[i] = postgresValue(item)
		}
		return items
	case map[string]any:
		fields := make(map[string]any, len(typed))
		for key, item := range typed {
			fields[key] = postgresValue(item)
		}
		return fields
	default:
		return postgresFallbackValue(value)
	}
}

// charText writes a "char" (the one-byte type of the catalogs, such as
// pg_class.relkind) and each element of a "char" array as its letter: pgx
// decodes it as a rune, which would otherwise read as its byte code. The zero
// byte of an empty "char" is the empty string.
func charText(oid uint32, value any) any {
	switch oid {
	case pgtype.QCharOID:
		return charLetter(value)
	case pgtype.QCharArrayOID:
		items, ok := value.([]any)
		if !ok {
			return value
		}
		letters := make([]any, len(items))
		for i, item := range items {
			letters[i] = charLetter(item)
		}
		return letters
	default:
		return value
	}
}

func charLetter(value any) any {
	letter, ok := value.(rune)
	if !ok {
		return value
	}
	if letter == 0 {
		return ""
	}
	return string(letter)
}

// jsonFloat keeps a finite float and writes NaN and the infinities as text,
// which JSON cannot carry.
func jsonFloat(value float64) any {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return fmt.Sprint(value)
	}
	return value
}

// numericText writes a numeric as the exact text of its digits: a float64 would
// round a value past 15 digits.
func numericText(value pgtype.Numeric) any {
	if !value.Valid {
		return nil
	}
	text, err := value.Value()
	if err != nil {
		return fmt.Sprint(value)
	}
	return text
}

func timeOfDay(micros int64) string {
	seconds := micros / microsPerSecond
	text := fmt.Sprintf(
		"%02d:%02d:%02d",
		seconds/secondsPerHour,
		seconds%secondsPerHour/secondsPerMin,
		seconds%secondsPerMin,
	)
	if fraction := micros % microsPerSecond; fraction != 0 {
		text += fmt.Sprintf(".%06d", fraction)
	}
	return text
}

// postgresFallbackValue converts the types with no case of their own: a type
// that writes itself (inet, macaddr, geometry), then any struct as its JSON.
func postgresFallbackValue(value any) any {
	if valuer, ok := value.(driver.Valuer); ok {
		if converted, err := valuer.Value(); err == nil {
			if _, same := converted.(driver.Valuer); !same {
				return postgresValue(converted)
			}
		}
	}
	if stringer, ok := value.(fmt.Stringer); ok {
		return stringer.String()
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	var decoded any
	if json.Unmarshal(encoded, &decoded) != nil {
		return fmt.Sprint(value)
	}
	return decoded
}

// postgresParam prepares a resolved param for binding. A JSON number reaches
// the node as float64; a whole one binds as an integer, so it fits an integer
// column as well as a numeric one.
func postgresParam(value any) any {
	if number, ok := value.(float64); ok && number == math.Trunc(number) && math.Abs(number) < 1<<53 {
		return int64(number)
	}
	return value
}

// reshapeArray rebuilds the nesting of a multi-dimensional array: pgx decodes
// every array into one flat list in row-major order and keeps its dimensions
// apart.
func reshapeArray(elements []any, dims []pgtype.ArrayDimension) any {
	if len(dims) <= 1 {
		return elements
	}
	size := int(dims[0].Length)
	if size <= 0 || len(elements)%size != 0 {
		return elements
	}
	step := len(elements) / size
	nested := make([]any, size)
	for i := range nested {
		nested[i] = reshapeArray(elements[i*step:(i+1)*step], dims[1:])
	}
	return nested
}
