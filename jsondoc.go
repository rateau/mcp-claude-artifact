package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
)

type jType int

const (
	jNull jType = iota
	jBool
	jNum
	jStr
	jArr
	jObj
)

// jVal is a JSON value that keeps object key order so credential files can be
// written back the way JSON.stringify would.
type jVal struct {
	typ     jType
	boolVal bool
	num     string
	str     string
	arr     []*jVal
	obj     []jPair
}

type jPair struct {
	key string
	val *jVal
}

func parseJSONDoc(text string) (*jVal, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	value, err := parseJVal(dec)
	if err != nil {
		return nil, err
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("trailing json")
		}
		return nil, err
	}
	return value, nil
}

func parseJVal(dec *json.Decoder) (*jVal, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			var obj []jPair
			for dec.More() {
				keyTok, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, ok := keyTok.(string)
				if !ok {
					return nil, fmt.Errorf("json object key")
				}
				val, err := parseJVal(dec)
				if err != nil {
					return nil, err
				}
				obj = append(obj, jPair{key: key, val: val})
			}
			end, err := dec.Token()
			if err != nil {
				return nil, err
			}
			if end != json.Delim('}') {
				return nil, fmt.Errorf("json object end")
			}
			return &jVal{typ: jObj, obj: obj}, nil
		case '[':
			var arr []*jVal
			for dec.More() {
				val, err := parseJVal(dec)
				if err != nil {
					return nil, err
				}
				arr = append(arr, val)
			}
			end, err := dec.Token()
			if err != nil {
				return nil, err
			}
			if end != json.Delim(']') {
				return nil, fmt.Errorf("json array end")
			}
			return &jVal{typ: jArr, arr: arr}, nil
		default:
			return nil, fmt.Errorf("json delimiter")
		}
	case string:
		return &jVal{typ: jStr, str: t}, nil
	case json.Number:
		return &jVal{typ: jNum, num: normalizeJSONNumber(string(t))}, nil
	case bool:
		return &jVal{typ: jBool, boolVal: t}, nil
	case nil:
		return &jVal{typ: jNull}, nil
	default:
		return nil, fmt.Errorf("json token %T", tok)
	}
}

func normalizeJSONNumber(raw string) string {
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return raw
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(f); err != nil {
		return raw
	}
	return strings.TrimRight(buf.String(), "\n")
}

func jString(s string) *jVal { return &jVal{typ: jStr, str: s} }

func jNumber(n int64) *jVal { return &jVal{typ: jNum, num: strconv.FormatInt(n, 10)} }

func (v *jVal) get(key string) *jVal {
	if v == nil || v.typ != jObj {
		return nil
	}
	for _, pair := range v.obj {
		if pair.key == key {
			return pair.val
		}
	}
	return nil
}

func (v *jVal) set(key string, val *jVal) {
	for i := range v.obj {
		if v.obj[i].key == key {
			v.obj[i].val = val
			return
		}
	}
	v.obj = append(v.obj, jPair{key: key, val: val})
}

func (v *jVal) stringify() string {
	var b strings.Builder
	v.write(&b, 0)
	return b.String()
}

func (v *jVal) write(b *strings.Builder, indent int) {
	if v == nil {
		b.WriteString("null")
		return
	}
	switch v.typ {
	case jNull:
		b.WriteString("null")
	case jBool:
		if v.boolVal {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case jNum:
		b.WriteString(v.num)
	case jStr:
		b.WriteString(marshalJSONString(v.str))
	case jArr:
		if len(v.arr) == 0 {
			b.WriteString("[]")
			return
		}
		b.WriteString("[\n")
		for i, item := range v.arr {
			writeIndent(b, indent+1)
			item.write(b, indent+1)
			if i != len(v.arr)-1 {
				b.WriteByte(',')
			}
			b.WriteByte('\n')
		}
		writeIndent(b, indent)
		b.WriteByte(']')
	case jObj:
		if len(v.obj) == 0 {
			b.WriteString("{}")
			return
		}
		b.WriteString("{\n")
		for i, pair := range v.obj {
			writeIndent(b, indent+1)
			b.WriteString(marshalJSONString(pair.key))
			b.WriteString(": ")
			pair.val.write(b, indent+1)
			if i != len(v.obj)-1 {
				b.WriteByte(',')
			}
			b.WriteByte('\n')
		}
		writeIndent(b, indent)
		b.WriteByte('}')
	default:
		b.WriteString("null")
	}
}

func writeIndent(b *strings.Builder, n int) {
	for i := 0; i < n; i++ {
		b.WriteString("  ")
	}
}

func marshalJSONString(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return strconv.Quote(s)
	}
	return strings.TrimRight(buf.String(), "\n")
}

func marshalIndentNoHTML(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimRight(buf.String(), "\n"), nil
}

func (v *jVal) number() (float64, bool) {
	if v == nil || v.typ != jNum {
		return 0, false
	}
	f, err := strconv.ParseFloat(v.num, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}
