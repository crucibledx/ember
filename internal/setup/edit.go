package setup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var envKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// envValue returns the last value of key in KEY=VALUE text; an `export ` prefix and matching quotes are allowed, as
// in shell profiles.
func envValue(data []byte, key string) (string, bool) {
	value, found := "", false
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := envLineValue(line, key); ok {
			value, found = v, true
		}
	}
	return value, found
}

// ParseEnv returns the variables of KEY=VALUE text read as envValue reads one: an `export ` prefix and matching quotes
// are allowed, a later line wins, and comments and lines without a variable name are skipped.
func ParseEnv(data []byte) map[string]string {
	vars := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		key, _, ok := strings.Cut(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "export ")), "=")
		if !ok || !envKey.MatchString(key) {
			continue
		}
		if value, ok := envLineValue(line, key); ok {
			vars[key] = value
		}
	}
	return vars
}

func envLineValue(line, key string) (string, bool) {
	line = strings.TrimSpace(line)
	line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
	rest, ok := strings.CutPrefix(line, key+"=")
	if !ok {
		return "", false
	}
	return unquote(rest), true
}

// unquote trims s and removes one pair of matching single or double quotes around it.
func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
		s = s[1 : len(s)-1]
	}
	return s
}

// setEnvLine sets key in KEY=VALUE text, replacing its lines in place or appending one, and keeps every other line.
func setEnvLine(data []byte, key, value string, merge bool) ([]byte, error) {
	if !envKey.MatchString(key) || strings.ContainsAny(value, "\r\n") {
		return nil, fmt.Errorf("%s: a key must be a variable name and a value a single line", key)
	}
	text := strings.TrimSuffix(string(data), "\n")
	var lines []string
	if text != "" {
		lines = strings.Split(text, "\n")
	}
	found := false
	for i, line := range lines {
		current, ok := envLineValue(line, key)
		if !ok {
			continue
		}
		next := value
		if merge {
			next = mergeList(current, value)
		}
		lines[i], found = key+"="+next, true
	}
	if !found {
		lines = append(lines, key+"="+value)
	}
	return []byte(strings.Join(lines, "\n") + "\n"), nil
}

// mergeList adds value to a comma-separated list unless it is already there.
func mergeList(list, value string) string {
	if list == "" {
		return value
	}
	if slices.Contains(strings.Split(list, ","), value) {
		return list
	}
	return list + "," + value
}

type member struct {
	key   string
	value json.RawMessage
}

var errNotObject = errors.New("not a JSON object")

// jsonValue returns the value at a dot path: a string's text, other JSON as written, or "" when absent.
func jsonValue(data []byte, path string) (string, error) {
	raw := json.RawMessage(data)
	for _, part := range strings.Split(path, ".") {
		if len(bytes.TrimSpace(raw)) == 0 {
			return "", nil
		}
		members, err := objectMembers(raw)
		if err != nil {
			return "", fmt.Errorf("%s: %w", path, err)
		}
		raw = nil
		for _, m := range members {
			if m.key == part {
				raw = m.value
			}
		}
		if raw == nil {
			return "", nil
		}
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text, nil
	}
	return string(raw), nil
}

// setJSONKey sets a string at a dot path, creating objects on the way. Every other key keeps its place and value; the
// file is re-indented with two spaces.
func setJSONKey(data []byte, path, value string, merge bool) ([]byte, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		data = []byte("{}")
	}
	updated, err := setMember(data, strings.Split(path, "."), value, merge)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var out bytes.Buffer
	if err := json.Indent(&out, updated, "", "  "); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

func setMember(raw json.RawMessage, parts []string, value string, merge bool) (json.RawMessage, error) {
	members, err := objectMembers(raw)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(members, func(m member) bool { return m.key == parts[0] })
	var next json.RawMessage
	if len(parts) == 1 {
		var current string
		if merge && i >= 0 && json.Unmarshal(members[i].value, &current) == nil {
			value = mergeList(current, value)
		}
		next = jsonString(value)
	} else {
		child := json.RawMessage("{}")
		if i >= 0 {
			child = members[i].value
		}
		if next, err = setMember(child, parts[1:], value, merge); err != nil {
			return nil, err
		}
	}
	if i >= 0 {
		members[i].value = next
	} else {
		members = append(members, member{key: parts[0], value: next})
	}
	var out bytes.Buffer
	out.WriteByte('{')
	for j, m := range members {
		if j > 0 {
			out.WriteByte(',')
		}
		out.Write(jsonString(m.key))
		out.WriteByte(':')
		out.Write(m.value)
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}

func objectMembers(raw json.RawMessage) ([]member, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return nil, errNotObject
	}
	var members []member
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return nil, errNotObject
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, fmt.Errorf("value of %q: %w", key, err)
		}
		members = append(members, member{key: key, value: value})
	}
	if _, err := dec.Token(); err != nil {
		return nil, errNotObject
	}
	return members, nil
}

// jsonString encodes s without HTML escaping, so existing keys such as "a&b" keep their spelling.
func jsonString(s string) json.RawMessage {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // encoding a string cannot fail
	return bytes.TrimSuffix(out.Bytes(), []byte("\n"))
}
