package backend

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"reflect"
	"strings"
	"unicode/utf8"
)

// Authentication bodies accept one small JSON object with exact field names.
// encoding/json alone allows duplicate keys, case-folded names and null values.
func readAuthJSON(w http.ResponseWriter, r *http.Request, value any, optional bool) error {
	if optional && (r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0) {
		return nil
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return NewError(http.StatusUnsupportedMediaType, "content_type", "请求须使用 application/json")
	}
	invalid := func() error {
		return NewError(http.StatusBadRequest, "invalid_json", "请求须为单个 JSON 对象，字段名称须准确且不重复，字段不能为 null，最多 16 KiB")
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if err != nil || !utf8.Valid(data) {
		return invalid()
	}
	if optional && len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	first, err := dec.Token()
	if err != nil || first != json.Delim('{') {
		return invalid()
	}
	typ := reflect.TypeOf(value).Elem()
	allowed := make(map[string]bool, typ.NumField())
	for i := 0; i < typ.NumField(); i++ {
		allowed[strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]] = true
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return invalid()
		}
		name, ok := key.(string)
		if !ok || !allowed[name] || fields[name] != nil {
			return invalid()
		}
		var raw json.RawMessage
		if err = dec.Decode(&raw); err != nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return invalid()
		}
		fields[name] = raw
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') {
		return invalid()
	}
	var extra any
	if dec.Decode(&extra) != io.EOF {
		return invalid()
	}
	encoded, err := json.Marshal(fields)
	if err != nil || json.Unmarshal(encoded, value) != nil {
		return invalid()
	}
	return nil
}
