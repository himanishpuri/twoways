// Package lang implements the workflow language: a small subset of Go syntax
// compiled to bytecode for a virtual machine whose state can be saved and
// restored between calls to the outside world.
package lang

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Value is a workflow value: nil, int64, string, bool, []any (a list) or
// map[string]any (a record). Values never change in place once built.
type Value = any

// Kind says whether a call to the outside world changes it or only asks it.
type Kind string

const (
	// Step is a call that changes the outside world.
	Step Kind = "step"
	// Wait asks the outside world a question and waits for the answer.
	Wait Kind = "wait"
)

// DecodeValue parses JSON into a Value. Numbers must be whole and fit in an
// int64.
func DecodeValue(b []byte) (Value, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("unexpected data after the JSON value")
	}
	return fromJSON(v)
}

func fromJSON(v any) (Value, error) {
	switch v := v.(type) {
	case json.Number:
		n, err := strconv.ParseInt(string(v), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("number %s is not a whole number that fits in 64 bits", v)
		}
		return n, nil
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			y, err := fromJSON(x)
			if err != nil {
				return nil, err
			}
			out[i] = y
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			y, err := fromJSON(x)
			if err != nil {
				return nil, err
			}
			out[k] = y
		}
		return out, nil
	}
	return v, nil
}

// Encode returns canonical JSON for v: sorted record keys, no HTML escaping
// and no trailing newline.
func Encode(v Value) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		panic(fmt.Sprintf("lang: cannot encode %T: %v", v, err))
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

// Equal reports whether two values are deeply equal.
func Equal(a, b Value) bool {
	switch x := a.(type) {
	case nil:
		return b == nil
	case int64:
		y, ok := b.(int64)
		return ok && x == y
	case string:
		y, ok := b.(string)
		return ok && x == y
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	}
	return bytes.Equal(Encode(a), Encode(b))
}

// FormatCall renders a call the way it appears in reports:
// payments.charge("o-1001",100).
func FormatCall(label string, args []Value) string {
	var sb strings.Builder
	sb.WriteString(label)
	sb.WriteByte('(')
	for i, a := range args {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.Write(Encode(a))
	}
	sb.WriteByte(')')
	return sb.String()
}

func typeName(v Value) string {
	switch v.(type) {
	case nil:
		return "nil"
	case int64:
		return "int"
	case string:
		return "string"
	case bool:
		return "bool"
	case []any:
		return "list"
	case map[string]any:
		return "record"
	}
	return fmt.Sprintf("%T", v)
}
