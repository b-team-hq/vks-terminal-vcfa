// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// The document is made of objects, whose fields keep their order, and lists of objects. A value is
// nil (null), a string, an object or a list.
type (
	field struct {
		key   string
		value any
	}
	object []field
	list   []object
)

// Terminal colours for the YAML: keys, strings, null and comments.
const (
	colorKey     = "\x1b[36m"
	colorString  = "\x1b[32m"
	colorFaint   = "\x1b[2m"
	colorDefault = "\x1b[0m"
)

// writeJSON writes the document as JSON, indented by two spaces.
func writeJSON(w io.Writer, doc object) error {
	var b strings.Builder
	jsonValue(&b, doc, 0)
	b.WriteString("\n")
	_, err := io.WriteString(w, b.String())
	return err
}

func jsonValue(b *strings.Builder, value any, indent int) {
	switch v := value.(type) {
	case nil:
		b.WriteString("null")
	case string:
		b.WriteString(jsonString(v))
	case object:
		if len(v) == 0 {
			b.WriteString("{}")
			return
		}
		b.WriteString("{\n")
		for i, f := range v {
			b.WriteString(spaces(indent+2) + jsonString(f.key) + ": ")
			jsonValue(b, f.value, indent+2)
			b.WriteString(comma(i, len(v)) + "\n")
		}
		b.WriteString(spaces(indent) + "}")
	case list:
		if len(v) == 0 {
			b.WriteString("[]")
			return
		}
		b.WriteString("[\n")
		for i, o := range v {
			b.WriteString(spaces(indent + 2))
			jsonValue(b, o, indent+2)
			b.WriteString(comma(i, len(v)) + "\n")
		}
		b.WriteString(spaces(indent) + "]")
	default:
		panic(fmt.Sprintf("toolbox: a %T in the document", value))
	}
}

func comma(i, n int) string {
	if i < n-1 {
		return ","
	}
	return ""
}

// jsonString quotes a string as JSON does, without escaping <, > and &. A JSON string is also a
// YAML double-quoted scalar.
func jsonString(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a string always encodes
	return strings.TrimSuffix(b.String(), "\n")
}

// writeYAML writes the document as block-style YAML, indented by two spaces, with list items
// indented under their key. color adds terminal colours.
func writeYAML(w io.Writer, doc object, color bool) error {
	y := yamlWriter{color: color}
	y.fields(doc, 0, "")
	_, err := io.WriteString(w, y.b.String())
	return err
}

// writeComment writes YAML comment lines, which leave the document as it is for a YAML reader.
func writeComment(w io.Writer, color bool, lines ...string) error {
	y := yamlWriter{color: color}
	for _, line := range lines {
		y.paint(colorFaint, "# "+line)
		y.b.WriteString("\n")
	}
	_, err := io.WriteString(w, y.b.String())
	return err
}

type yamlWriter struct {
	b     strings.Builder
	color bool
}

// fields writes an object's fields at indent spaces; the first line starts with first instead,
// which for a list item is its "- ".
func (y *yamlWriter) fields(o object, indent int, first string) {
	for i, f := range o {
		if i == 0 {
			y.b.WriteString(first)
		} else {
			y.b.WriteString(spaces(indent))
		}
		y.paint(colorKey, yamlScalar(f.key))
		y.b.WriteString(":")
		switch v := f.value.(type) {
		case nil:
			y.b.WriteString(" ")
			y.paint(colorFaint, "null")
		case string:
			y.b.WriteString(" ")
			y.paint(colorString, yamlScalar(v))
		case object:
			if len(v) > 0 {
				y.b.WriteString("\n")
				y.fields(v, indent+2, spaces(indent+2))
				continue
			}
			y.b.WriteString(" {}")
		case list:
			if len(v) > 0 {
				y.b.WriteString("\n")
				for _, item := range v {
					if len(item) == 0 {
						y.b.WriteString(spaces(indent+2) + "- {}\n")
						continue
					}
					y.fields(item, indent+4, spaces(indent+2)+"- ")
				}
				continue
			}
			y.b.WriteString(" []")
		default:
			panic(fmt.Sprintf("toolbox: a %T in the document", f.value))
		}
		y.b.WriteString("\n")
	}
}

func (y *yamlWriter) paint(color, s string) {
	if y.color {
		y.b.WriteString(color + s + colorDefault)
	} else {
		y.b.WriteString(s)
	}
}

var (
	// plain: a string YAML may leave unquoted: no spaces, no ": " or " #", no leading indicator.
	plain = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:@+-]*$`)
	// date: a YAML 1.1 timestamp, or a sexagesimal number such as 1:20.
	dateOrClock = regexp.MustCompile(`^[0-9]{4}-[0-9]{1,2}-[0-9]{1,2}|^[0-9][0-9_]*(:[0-9]+)+`)
	// reserved: the words YAML 1.1 or 1.2 reads as a boolean or null.
	reserved = map[string]bool{"y": true, "n": true, "yes": true, "no": true, "true": true,
		"false": true, "on": true, "off": true, "null": true}
)

// yamlScalar writes a string so that every YAML reader reads it back as that string: plain where
// that is safe, else double-quoted. A version such as 1.36 is quoted, as YAML would read it as a
// number.
func yamlScalar(s string) string {
	if plain.MatchString(s) && !strings.HasSuffix(s, ":") && !reserved[strings.ToLower(s)] &&
		!dateOrClock.MatchString(s) && !isNumber(s) {
		return s
	}
	return jsonString(s)
}

func isNumber(s string) bool {
	if _, err := strconv.ParseFloat(s, 64); err == nil {
		return true
	}
	_, err := strconv.ParseInt(s, 0, 64)
	return err == nil
}

func spaces(n int) string { return strings.Repeat(" ", n) }
