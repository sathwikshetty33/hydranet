package sqldata

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Type of a column.
type Type int

const (
	Text Type = iota
	Int
	Numeric
	Timestamp
	Bool
)

var types = map[string]Type{"": Text, "text": Text, "int": Int, "numeric": Numeric, "timestamp": Timestamp, "bool": Bool}

// TimeLayout is how timestamps are written in a profile.
const TimeLayout = "2006-01-02 15:04:05"

// Column is written as "name" or "name type". Without a type it is text. An empty value in
// a column of another type is NULL.
type Column struct {
	Name string
	Type Type
}

func (c *Column) UnmarshalJSON(data []byte) error {
	var text string
	if err := json.Unmarshal(data, &text); err != nil {
		return err
	}
	name, kind, _ := strings.Cut(text, " ")
	t, ok := types[kind]
	if !ok || name == "" {
		return fmt.Errorf("invalid column %q", text)
	}
	*c = Column{name, t}
	return nil
}

// Null says whether a value of the column is NULL.
func (c Column) Null(value string) bool { return value == "" && c.Type != Text }

func (c Column) check(value string) error {
	var err error
	switch {
	case c.Null(value):
	case c.Type == Int:
		_, err = strconv.ParseInt(value, 10, 32)
	case c.Type == Numeric:
		if strings.Trim(value, "0123456789.-") != "" {
			return fmt.Errorf("%q is not a number", value)
		}
		_, err = strconv.ParseFloat(value, 64)
	case c.Type == Timestamp:
		_, err = time.Parse(TimeLayout, value)
	case c.Type == Bool && value != "t" && value != "f":
		return fmt.Errorf("%q is not t or f", value)
	}
	return err
}

// convert writes a value of a query like the values of a profile.
func (c Column) convert(value string) (string, error) {
	switch {
	case c.Type == Bool:
		if v, ok := map[string]string{"1": "t", "0": "f", "true": "t", "false": "f"}[strings.ToLower(value)]; ok {
			value = v
		}
	case c.Type == Timestamp:
		for _, layout := range []string{"2006-01-02 15:04:05.999999999Z07:00", "2006-01-02T15:04:05.999999999Z07:00", "2006-01-02 15:04:05.999999999-07",
			"2006-01-02 15:04:05.999999999", "2006-01-02T15:04:05.999999999", "2006-01-02"} {
			if t, err := time.Parse(layout, value); err == nil {
				value = t.UTC().Format(TimeLayout)
				break
			}
		}
	}
	if err := c.check(value); err != nil || c.Null(value) {
		return "", &Error{Kind: BadValue, Object: value, Type: c.Type}
	}
	return value, nil
}

// texts are columns without a type.
func texts(names ...string) []Column {
	var columns []Column
	for _, n := range names {
		columns = append(columns, Column{Name: n})
	}
	return columns
}
