package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"unicode/utf8"
)

type object = map[string]any

func Validate(schema, answer string) error {
	var s, v any
	if e := json.Unmarshal([]byte(schema), &s); e != nil {
		return fmt.Errorf("invalid schema %w", e)
	}
	if e := json.Unmarshal([]byte(answer), &v); e != nil {
		return fmt.Errorf("invalid JSON answer %w", e)
	}
	return validate(s, v, "$")
}
func validate(schema, v any, path string) error {
	if b, ok := schema.(bool); ok {
		if b {
			return nil
		}
		return errors.New("disallowed value at " + path)
	}
	s, ok := schema.(object)
	if !ok {
		return errors.New("invalid schema at " + path)
	}
	fail := func(k string) error { return fmt.Errorf("schema violation at %s (%s)", path, k) }
	typ := "null"
	switch v.(type) {
	case string:
		typ = "string"
	case float64:
		typ = "number"
	case object:
		typ = "object"
	case []any:
		typ = "array"
	case bool:
		typ = "boolean"
	}
	for k, rule := range s {
		switch k {
		case "title", "description", "default", "examples", "$schema", "$id", "$comment", "properties", "items", "additionalProperties", "required", "minLength", "maxLength", "pattern", "minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "minItems", "maxItems", "uniqueItems", "minProperties", "maxProperties":
		case "type":
			valid := func(t any) bool { return typ == t || t == "integer" && typ == "number" && math.Trunc(v.(float64)) == v }
			match := valid(rule)
			if ts, ok := rule.([]any); ok {
				for _, t := range ts {
					match = match || valid(t)
				}
			}
			if !match {
				return fail(k)
			}
		case "enum":
			values, _ := rule.([]any)
			found := false
			for _, a := range values {
				if reflect.DeepEqual(a, v) {
					found = true
				}
			}
			if !found {
				return fail(k)
			}
		case "const":
			if !reflect.DeepEqual(rule, v) {
				return fail(k)
			}
		case "not":
			if validate(rule, v, path) == nil {
				return fail(k)
			}
		case "oneOf", "anyOf", "allOf":
			choices, ok := rule.([]any)
			if !ok {
				return fail(k)
			}
			count := 0
			for _, a := range choices {
				if validate(a, v, path) == nil {
					count++
				}
			}
			if k == "oneOf" && count != 1 || k == "anyOf" && count == 0 || k == "allOf" && count != len(choices) {
				return fail(k)
			}
		default:
			return fmt.Errorf("unsupported schema keyword %q", k)
		}
	}
	length := func(n int, suffix string) error {
		if l, ok := s["min"+suffix].(float64); ok && float64(n) < l {
			return fail("min" + suffix)
		}
		if l, ok := s["max"+suffix].(float64); ok && float64(n) > l {
			return fail("max" + suffix)
		}
		return nil
	}
	switch x := v.(type) {
	case object:
		if e := length(len(x), "Properties"); e != nil {
			return e
		}
		props, _ := s["properties"].(object)
		req, _ := s["required"].([]any)
		for _, name := range req {
			key, ok := name.(string)
			if !ok {
				return fail("required")
			}
			if _, ok = x[key]; !ok {
				return fail("missing " + key)
			}
		}
		for key, value := range x {
			rule, ok := props[key]
			if !ok {
				rule, ok = s["additionalProperties"]
			}
			if ok {
				if e := validate(rule, value, path+"."+key); e != nil {
					return e
				}
			}
		}
	case string:
		if e := length(utf8.RuneCountInString(x), "Length"); e != nil {
			return e
		}
		if p, ok := s["pattern"].(string); ok {
			if match, e := regexp.MatchString(p, x); e != nil || !match {
				return fail("pattern")
			}
		}
	case float64:
		for _, k := range []string{"minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum"} {
			if n, ok := s[k].(float64); ok && (k == "minimum" && x < n || k == "maximum" && x > n || k == "exclusiveMinimum" && x <= n || k == "exclusiveMaximum" && x >= n) {
				return fail(k)
			}
		}
	case []any:
		if e := length(len(x), "Items"); e != nil {
			return e
		}
		for i, value := range x {
			if rule, ok := s["items"]; ok {
				if e := validate(rule, value, fmt.Sprintf("%s[%d]", path, i)); e != nil {
					return e
				}
			}
			if s["uniqueItems"] == true {
				for _, p := range x[:i] {
					if reflect.DeepEqual(p, value) {
						return fail("uniqueItems")
					}
				}
			}
		}
	}
	return nil
}
