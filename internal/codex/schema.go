package codex

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
)

// strictSchema adapts a schema to OpenAI's structured output, where every
// property is required and some keywords are not supported. Optional properties
// may be null instead. The engine still validates the result with the original.
func strictSchema(raw json.RawMessage) ([]byte, error) {
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		return nil, err
	}
	return json.Marshal(strict(schema))
}

func strict(schema map[string]any) map[string]any {
	schema = maps.Clone(schema)
	for _, keyword := range []string{"format", "minLength", "maxLength"} {
		delete(schema, keyword)
	}
	if items, ok := schema["items"].(map[string]any); ok {
		schema["items"] = strict(items)
	}
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		return schema
	}
	required, _ := schema["required"].([]any)
	names := []string{}
	converted := map[string]any{}
	for name, value := range properties {
		names = append(names, name)
		property, _ := value.(map[string]any)
		property = strict(property)
		if !slices.Contains(required, any(name)) {
			property = map[string]any{"anyOf": []any{property, map[string]any{"type": "null"}}}
		}
		converted[name] = property
	}
	slices.Sort(names)
	schema["properties"], schema["required"] = converted, names
	return schema
}

// dropNulls removes the optional properties that the model left empty.
func dropNulls(raw []byte) (json.RawMessage, error) {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, fmt.Errorf("invalid Codex structured result: %w", err)
	}
	return json.Marshal(withoutNulls(value))
}

func withoutNulls(value any) any {
	switch value := value.(type) {
	case map[string]any:
		for name, member := range value {
			if member == nil {
				delete(value, name)
			} else {
				value[name] = withoutNulls(member)
			}
		}
	case []any:
		for i, member := range value {
			value[i] = withoutNulls(member)
		}
	}
	return value
}
