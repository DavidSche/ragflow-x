package repository

import "time"

// parseAggregateTime reads a timestamp that came back from an aggregate (`MIN(x)`,
// `MAX(x)`) rather than from a model column.
//
// Aggregates lose the column's declared type, so the SQL drivers disagree about what they
// hand back: Postgres returns `time.Time`, while SQLite (whose datetime columns are text)
// returns the stored string. Scanning straight into `*time.Time` therefore works on one
// dialect and fails on the other, which is a bug that only shows up in whichever
// environment the tests do not run in. Callers scan into `any` and let this function say
// what it is.
//
// It returns false rather than a zero time when the value is NULL (an empty group) or a
// shape it does not recognise, so a caller can never mistake "no rows" for "1970".
func parseAggregateTime(value any) (time.Time, bool) {
	switch typed := value.(type) {
	case time.Time:
		return typed.UTC(), true
	case string:
		return parseSQLiteTimeText(typed)
	case []byte:
		return parseSQLiteTimeText(string(typed))
	default:
		return time.Time{}, false
	}
}

// parseSQLiteTimeText parses the two shapes GORM's SQLite driver writes: the driver
// default (`2006-01-02 15:04:05.999999999-07:00`) and RFC3339. Anything else is refused
// instead of guessed — a timestamp read wrong is worse than a timestamp reported absent.
func parseSQLiteTimeText(text string) (time.Time, bool) {
	layouts := []string{
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		time.RFC3339Nano,
		time.RFC3339,
	}
	for _, layout := range layouts {
		if parsed, err := time.Parse(layout, text); err == nil {
			return parsed.UTC(), true
		}
	}
	return time.Time{}, false
}

// parseFilterDate attempts to parse a date string as either RFC3339 or
// date-only (YYYY-MM-DD). Returns the parsed time and true on success,
// or zero time and false if the string is empty or unparseable.
func parseFilterDate(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	// Try full RFC3339 first
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	// Try date-only
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t, true
	}
	return time.Time{}, false
}
