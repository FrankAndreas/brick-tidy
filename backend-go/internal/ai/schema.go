package ai

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
)

type schema struct {
	Type                 string             `json:"type"`
	Properties           map[string]*schema `json:"properties"`
	Items                *schema            `json:"items"`
	Required             []string           `json:"required"`
	AdditionalProperties *bool              `json:"additionalProperties"`
}

// member is one key of a JSON object, in the order it was written.
type member struct {
	key   string
	value json.RawMessage
}

// SchemaErrors checks value against the small JSON-schema subset our schemas use.
func SchemaErrors(value, schemaJSON json.RawMessage) ([]string, error) {
	var s schema
	if err := json.Unmarshal(schemaJSON, &s); err != nil {
		return nil, err
	}
	if !json.Valid(value) {
		return nil, fmt.Errorf("not JSON")
	}
	return check(bytes.TrimSpace(value), &s, "$"), nil
}

// check takes valid JSON without surrounding space.
func check(value json.RawMessage, s *schema, path string) []string {
	var errors []string
	switch s.Type {
	case "object":
		if value[0] != '{' {
			return []string{path + " is not an object"}
		}
		members := objectMembers(value)
		for _, key := range s.Required {
			if !slices.ContainsFunc(members, func(m member) bool { return m.key == key }) {
				errors = append(errors, path+"."+key+" is missing")
			}
		}
		for _, m := range members {
			if property, ok := s.Properties[m.key]; ok {
				errors = append(errors, check(m.value, property, path+"."+m.key)...)
			} else if s.AdditionalProperties != nil && !*s.AdditionalProperties {
				errors = append(errors, path+"."+m.key+" is not allowed")
			}
		}
	case "array":
		if value[0] != '[' {
			return []string{path + " is not an array"}
		}
		var items []json.RawMessage
		_ = json.Unmarshal(value, &items) // valid JSON
		for i, item := range items {
			errors = append(errors, check(item, s.Items, fmt.Sprintf("%s[%d]", path, i))...)
		}
	case "string":
		if value[0] != '"' {
			return []string{path + " is not a string"}
		}
	case "number":
		if value[0] != '-' && (value[0] < '0' || value[0] > '9') {
			return []string{path + " is not a number"}
		}
	}
	return errors
}

// objectMembers reads a valid JSON object as Python's dict: the order of the first of equal keys, the value of the last.
func objectMembers(value json.RawMessage) []member {
	decoder := json.NewDecoder(bytes.NewReader(value))
	_, _ = decoder.Token() // the "{"
	var members []member
	at := map[string]int{}
	for decoder.More() {
		key, _ := decoder.Token()
		m := member{key: fmt.Sprint(key)}
		if decoder.Decode(&m.value) != nil {
			break
		}
		if i, ok := at[m.key]; ok {
			members[i] = m
			continue
		}
		at[m.key] = len(members)
		members = append(members, m)
	}
	return members
}
