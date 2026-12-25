// Package contract implements the JSON Schema keywords used by the editorial contracts.
package contract

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"path"
	"slices"
	"strings"
	"unicode/utf8"
)

type Schema struct {
	Ref        string             `json:"$ref"`
	Type       string             `json:"type"`
	Additional *bool              `json:"additionalProperties"`
	Required   []string           `json:"required"`
	Properties map[string]*Schema `json:"properties"`
	Items      *Schema            `json:"items"`
	MinItems   int                `json:"minItems"`
	MaxItems   int                `json:"maxItems"`
	MinLength  int                `json:"minLength"`
	MaxLength  int                `json:"maxLength"`
	Format     string             `json:"format"`
	Enum       []string           `json:"enum"`
}

func Decode(data []byte, target any) error {
	if !utf8.Valid(data) {
		return fmt.Errorf("invalid UTF-8")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return fmt.Errorf("expected one JSON value")
	}
	return nil
}

func Load(files fs.FS, name string) (*Schema, json.RawMessage, error) {
	raw, err := fs.ReadFile(files, name)
	if err != nil {
		return nil, nil, err
	}
	schema, err := resolve(files, name, raw, 0)
	return schema, raw, err
}

func resolve(files fs.FS, name string, raw []byte, depth int) (*Schema, error) {
	var schema *Schema
	if err := Decode(raw, &schema); err != nil {
		return nil, err
	}
	return schema.expand(files, name, depth)
}

func (s *Schema) expand(files fs.FS, name string, depth int) (*Schema, error) {
	if s == nil || depth > 32 {
		return nil, fmt.Errorf("missing or recursive schema in %s", name)
	}
	if s.Ref != "" {
		file, fragment, _ := strings.Cut(s.Ref, "#")
		ref := path.Join(path.Dir(name), file)
		raw, err := fs.ReadFile(files, ref)
		if err != nil {
			return nil, err
		}
		for _, key := range strings.Split(strings.TrimPrefix(fragment, "/"), "/") {
			if key == "" {
				continue
			}
			var fields map[string]json.RawMessage
			if err := Decode(raw, &fields); err != nil {
				return nil, err
			}
			raw = fields[key]
		}
		return resolve(files, ref, raw, depth+1)
	}
	switch s.Type {
	case "object":
		if s.Additional == nil || *s.Additional {
			return nil, fmt.Errorf("schema objects must declare additionalProperties: false")
		}
		for _, key := range s.Required {
			if _, exists := s.Properties[key]; !exists {
				return nil, fmt.Errorf("undeclared required property %s", key)
			}
		}
		for key, property := range s.Properties {
			resolved, err := property.expand(files, name, depth+1)
			if err != nil {
				return nil, err
			}
			s.Properties[key] = resolved
		}
	case "array":
		item, err := s.Items.expand(files, name, depth+1)
		if err != nil {
			return nil, err
		}
		s.Items = item
	case "string":
		if s.Format != "" && s.Format != "uri" {
			return nil, fmt.Errorf("unsupported format %s", s.Format)
		}
	default:
		return nil, fmt.Errorf("unsupported schema type %q", s.Type)
	}
	return s, nil
}

func (s *Schema) Validate(data []byte) error {
	var value any
	if err := Decode(data, &value); err != nil {
		return err
	}
	return s.check(value, "$")
}

func (s *Schema) check(value any, at string) error {
	switch s.Type {
	case "object":
		object, ok := value.(map[string]any)
		if !ok {
			break
		}
		for _, key := range s.Required {
			if _, exists := object[key]; !exists {
				return fmt.Errorf("%s.%s is required", at, key)
			}
		}
		for key, field := range object {
			property, exists := s.Properties[key]
			if !exists {
				return fmt.Errorf("%s.%s is unexpected", at, key)
			}
			if err := property.check(field, at+"."+key); err != nil {
				return err
			}
		}
		return nil
	case "array":
		items, ok := value.([]any)
		if !ok || len(items) < s.MinItems || (s.MaxItems > 0 && len(items) > s.MaxItems) {
			break
		}
		for i, item := range items {
			if err := s.Items.check(item, fmt.Sprintf("%s[%d]", at, i)); err != nil {
				return err
			}
		}
		return nil
	case "string":
		value, ok := value.(string)
		if !ok || utf8.RuneCountInString(strings.TrimSpace(value)) < s.MinLength ||
			(s.MaxLength > 0 && utf8.RuneCountInString(value) > s.MaxLength) ||
			(len(s.Enum) > 0 && !slices.Contains(s.Enum, value)) {
			break
		}
		if s.Format == "uri" {
			u, err := url.Parse(value)
			if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
				return fmt.Errorf("%s must be an HTTP(S) source URL without credentials", at)
			}
		}
		return nil
	}
	return fmt.Errorf("%s does not satisfy its %s schema", at, s.Type)
}
