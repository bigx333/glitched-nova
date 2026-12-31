package toolview

import (
	"encoding/json"
	"strings"
)

// object is a JSON object with its members in the order they came.
type object []member

type member struct {
	key   string
	value any
}

func (o object) get(key string) any {
	for _, m := range o {
		if m.key == key {
			return m.value
		}
	}
	return nil
}

// text returns the first of keys that has something to read.
func (o object) text(keys ...string) string {
	for _, k := range keys {
		if s := readable(o.get(k), 0); s != "" {
			return s
		}
	}
	return ""
}

// exact returns the first of keys that is a text, with all of its space.
func (o object) exact(keys ...string) string {
	for _, k := range keys {
		if s, _ := o.get(k).(string); s != "" {
			return s
		}
	}
	return ""
}

// object returns the first of keys that is an object, or a text with one.
func (o object) object(keys ...string) object {
	for _, k := range keys {
		switch v := o.get(k).(type) {
		case object:
			return v
		case string:
			if in, _ := parseObject(v); in != nil {
				return in
			}
		}
	}
	return nil
}

// parseObject reads s as a JSON object. The hub cuts long arguments, so what
// is there of one that ends early counts too; whole tells the two apart.
func parseObject(s string) (o object, whole bool) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "{") {
		return nil, false
	}
	dec := json.NewDecoder(strings.NewReader(s))
	if v, err := value(dec); err == nil {
		o, _ = v.(object)
		return o, true
	}
	v, _ := value(json.NewDecoder(strings.NewReader(mend(s))))
	o, _ = v.(object)
	return o, false
}

// afterFirst returns what follows the JSON value that s begins with.
func afterFirst(s string) string {
	dec := json.NewDecoder(strings.NewReader(s))
	if _, err := value(dec); err != nil {
		return ""
	}
	return strings.TrimSpace(s[dec.InputOffset():])
}

// mend closes what a cut JSON text has open.
func mend(s string) string {
	s = strings.TrimSuffix(strings.TrimSuffix(s, "..."), "…")
	var open []byte
	inText, escaped := false, false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case escaped:
			escaped = false
		case inText && c == '\\':
			escaped = true
		case c == '"':
			inText = !inText
		case inText:
		case c == '{':
			open = append(open, '}')
		case c == '[':
			open = append(open, ']')
		case (c == '}' || c == ']') && len(open) > 0:
			open = open[:len(open)-1]
		}
	}
	if escaped {
		s = s[:len(s)-1]
	}
	if inText {
		if i := strings.LastIndex(s, `\u`); i >= 0 && len(s)-i < 6 {
			s = s[:i]
		}
		s += `…"`
	}
	for i := len(open) - 1; i >= 0; i-- {
		s += string(open[i])
	}
	return s
}

// value reads the next value. What came before an error is returned with it.
func value(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch tok {
	case json.Delim('{'):
		o := object{}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return o, err
			}
			name, ok := key.(string)
			if !ok {
				return o, nil
			}
			v, err := value(dec)
			if err != nil {
				if v != nil {
					o = append(o, member{name, v})
				}
				return o, err
			}
			o = append(o, member{name, v})
		}
		_, err := dec.Token()
		return o, err
	case json.Delim('['):
		var a []any
		for dec.More() {
			v, err := value(dec)
			if err != nil {
				return a, err
			}
			a = append(a, v)
		}
		_, err := dec.Token()
		return a, err
	}
	return tok, nil
}

// Result reads what a call gave: as labelled lines if it is an object, and
// otherwise as text.
func Result(output string, names Names) (fields []Field, text string) {
	s := strings.TrimSpace(output)
	if o, whole := parseObject(s); o != nil {
		fields = o.fields(names)
		rest := afterFirst(s)
		switch {
		case !whole && len(fields) == 0:
			return nil, output // It only begins like an object.
		case rest == "" && len(fields) == 0:
			return nil, "Done"
		case rest == "":
			return fields, ""
		case strings.HasPrefix(rest, "{") && afterFirst(rest) != "":
			return nil, output // a log, with an object on each line
		}
		more, text := Result(rest, names)
		if fields = append(fields, more...); len(fields) > 0 && empty.MatchString(text) {
			text = ""
		}
		return fields, text
	}
	if strings.HasPrefix(s, "[") {
		if v, err := value(json.NewDecoder(strings.NewReader(s))); err == nil && afterFirst(s) == "" {
			return nil, readable(v, 0)
		}
	}
	return nil, output // with the space that it begins with
}
