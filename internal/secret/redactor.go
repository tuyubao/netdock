package secret

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"time"
)

// RedactionPlaceholder replaces every value that was classified as sensitive.
const RedactionPlaceholder = "[REDACTED]"

// sensitiveNameFragments are matched against a normalized field name. The
// fragments are deliberately specific: a bare "key" would wrongly redact
// harmless metadata such as "key_version" or "runtime_key".
var sensitiveNameFragments = []string{
	"password",
	"passwd",
	"secret",
	"token",
	"authorization",
	"apikey",
	"privatekey",
	"cookie",
	"passphrase",
	"credential",
	"uuid",
}

// safeNames lists normalized field names that carry metadata even though
// their spelling contains a sensitive looking word.
var safeNames = map[string]bool{
	"keyversion":      true,
	"runtimekey":      true,
	"idempotencykey":  true,
	"trafficlimit":    true,
	"listenport":      true,
	"generation":      true,
	"desiredpresent":  true,
	"username":        true,
	"usertokenlimit":  true,
	"tokenbudget":     true,
	"secretrotatedat": true,
}

var (
	// reUUID matches a canonical UUID anywhere inside a string.
	reUUID = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

	// reURLCredentials matches the userinfo section of a URL.
	reURLCredentials = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.\-]*://[^\s:/@]+:)([^\s:/@]+)(@)`)

	// reAuthorization matches an Authorization header with its credential.
	reAuthorization = regexp.MustCompile(`(?i)\b(authorization|proxy-authorization)\s*[:=]\s*[^\s,;]+(?:\s+[^\s,;]+)?`)

	// reAssignment matches "<sensitive name><separator><value>" inside a
	// free form string.
	reAssignment = regexp.MustCompile(
		`(?i)([A-Za-z0-9_.\-]*(?:password|passwd|secret|token|api[_-]?key|authorization|passphrase|credential|private[_-]?key|cookie|uuid)[A-Za-z0-9_.\-]*)(["']?\s*[:=]\s*)(["']?)([^"'\s,;&}]+)`)
)

var (
	timeType  = reflect.TypeOf(time.Time{})
	errorType = reflect.TypeOf((*error)(nil)).Elem()
)

// Redactor removes sensitive values from arbitrary data before it is logged,
// diffed, or persisted. It is safe for concurrent use.
//
// The redactor works on two levels: field names decide whether a value is
// sensitive, and the value itself is inspected for credential shapes such as
// UUIDs, Authorization headers, URL userinfo, and "key=value" assignments.
type Redactor struct{}

// NewRedactor returns a redactor with the default rules.
func NewRedactor() *Redactor {
	return &Redactor{}
}

// Redact returns a redacted copy of value. The input is never modified.
func (r *Redactor) Redact(value any) any {
	return r.redactValue(reflect.ValueOf(value), "")
}

// RedactJSON returns the redacted value encoded as JSON.
func (r *Redactor) RedactJSON(value any) (string, error) {
	encoded, err := json.Marshal(r.Redact(value))
	if err != nil {
		return "", fmt.Errorf("secret: encode redacted value: %w", err)
	}
	return string(encoded), nil
}

// RedactString redacts a single string.
func (r *Redactor) RedactString(value string) string {
	return r.redactString(value)
}

// redactValue walks a value and rebuilds it with sensitive parts replaced.
func (r *Redactor) redactValue(v reflect.Value, key string) any {
	if !v.IsValid() {
		return nil
	}
	switch v.Kind() {
	case reflect.Interface:
		if v.IsNil() {
			return nil
		}
		return r.redactValue(v.Elem(), key)
	case reflect.Ptr:
		if v.IsNil() {
			return nil
		}
	}

	if v.CanInterface() {
		if err, ok := v.Interface().(error); ok {
			return r.redactString(err.Error())
		}
		if v.Type() == timeType {
			return v.Interface().(time.Time).UTC().Format(time.RFC3339Nano)
		}
	}

	switch v.Kind() {
	case reflect.Ptr:
		return r.redactValue(v.Elem(), key)
	case reflect.Map:
		out := make(map[string]any, v.Len())
		for _, k := range v.MapKeys() {
			name := fmt.Sprint(k.Interface())
			if isSensitiveName(name) {
				out[name] = RedactionPlaceholder
				continue
			}
			out[name] = r.redactValue(v.MapIndex(k), name)
		}
		return out
	case reflect.Slice:
		if v.IsNil() {
			return nil
		}
		return r.redactElements(v, key)
	case reflect.Array:
		return r.redactElements(v, key)
	case reflect.Struct:
		out := make(map[string]any)
		t := v.Type()
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if f.PkgPath != "" {
				continue
			}
			name, ok := jsonFieldName(f)
			if !ok {
				continue
			}
			if isSensitiveName(name) {
				out[name] = RedactionPlaceholder
				continue
			}
			out[name] = r.redactValue(v.Field(i), name)
		}
		return out
	case reflect.String:
		if isSensitiveName(key) {
			return RedactionPlaceholder
		}
		return r.redactString(v.String())
	case reflect.Bool:
		return v.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int()
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return v.Uint()
	case reflect.Float32, reflect.Float64:
		return v.Float()
	default:
		if v.CanInterface() {
			return r.redactString(fmt.Sprint(v.Interface()))
		}
		return nil
	}
}

// redactElements redacts every element of a slice or an array.
func (r *Redactor) redactElements(v reflect.Value, key string) []any {
	out := make([]any, 0, v.Len())
	for i := 0; i < v.Len(); i++ {
		out = append(out, r.redactValue(v.Index(i), key))
	}
	return out
}

// redactString redacts credentials that appear inside a free form string.
func (r *Redactor) redactString(s string) string {
	if s == "" {
		return s
	}

	// A JSON document embedded in a string is redacted structurally so that
	// its inner field names are honoured.
	if trimmed := strings.TrimSpace(s); strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		var parsed any
		if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
			if encoded, err := json.Marshal(r.redactValue(reflect.ValueOf(parsed), "")); err == nil {
				return string(encoded)
			}
		}
	}

	out := reURLCredentials.ReplaceAllString(s, "${1}"+RedactionPlaceholder+"${3}")
	out = reAuthorization.ReplaceAllString(out, "${1}: "+RedactionPlaceholder)
	out = reAssignment.ReplaceAllString(out, "${1}${2}${3}"+RedactionPlaceholder)
	if reUUID.MatchString(out) {
		return RedactionPlaceholder
	}
	return out
}

// isSensitiveName reports whether a field name denotes a secret.
func isSensitiveName(name string) bool {
	normalized := normalizeName(name)
	if normalized == "" {
		return false
	}
	if safeNames[normalized] {
		return false
	}
	for _, fragment := range sensitiveNameFragments {
		if strings.Contains(normalized, fragment) {
			return true
		}
	}
	return false
}

// normalizeName lowercases a field name and removes the separators that carry
// no meaning for the sensitivity check.
func normalizeName(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range strings.ToLower(name) {
		switch r {
		case '_', '-', ' ', '.', '/':
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// jsonFieldName returns the JSON name of a struct field. The second result is
// false when the field is excluded from the JSON representation.
func jsonFieldName(f reflect.StructField) (string, bool) {
	tag := f.Tag.Get("json")
	if tag == "-" {
		return "", false
	}
	name := strings.Split(tag, ",")[0]
	if name == "" {
		name = f.Name
	}
	return name, true
}
