// Package media defines provider-agnostic media server models and contracts.
package media

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
)

// FlexInt unmarshals JSON numbers or numeric strings into int.
type FlexInt int

func (f *FlexInt) UnmarshalJSON(data []byte) error {
	raw := bytes.TrimSpace(data)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		*f = 0
		return nil
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			*f = 0
			return nil
		}
		n, err := strconv.Atoi(s)
		if err != nil {
			return err
		}
		*f = FlexInt(n)
		return nil
	}
	var n int
	if err := json.Unmarshal(raw, &n); err != nil {
		return err
	}
	*f = FlexInt(n)
	return nil
}

// FlexInt64 unmarshals JSON numbers or numeric strings into int64.
type FlexInt64 int64

func (f *FlexInt64) UnmarshalJSON(data []byte) error {
	raw := bytes.TrimSpace(data)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		*f = 0
		return nil
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			*f = 0
			return nil
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return err
		}
		*f = FlexInt64(n)
		return nil
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err != nil {
		return err
	}
	*f = FlexInt64(n)
	return nil
}

// FlexBool unmarshals JSON booleans, integers (0/1), or boolean strings.
type FlexBool bool

func (f FlexBool) Bool() bool { return bool(f) }

func (f *FlexBool) UnmarshalJSON(data []byte) error {
	raw := bytes.TrimSpace(data)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		*f = false
		return nil
	}
	switch string(raw) {
	case "true", "1", `"true"`, `"1"`:
		*f = true
		return nil
	case "false", "0", `"false"`, `"0"`, `""`:
		*f = false
		return nil
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			*f = false
			return nil
		}
		b, err := strconv.ParseBool(s)
		if err != nil {
			return err
		}
		*f = FlexBool(b)
		return nil
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err != nil {
		return err
	}
	*f = FlexBool(b)
	return nil
}

// FlexString unmarshals JSON strings or integers into string (e.g. Plex
// numeric version IDs and Emby hex/UUID MediaSource IDs).
type FlexString string

func (f *FlexString) UnmarshalJSON(data []byte) error {
	raw := bytes.TrimSpace(data)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		*f = ""
		return nil
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return err
		}
		*f = FlexString(s)
		return nil
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err != nil {
		return err
	}
	*f = FlexString(strconv.FormatInt(n, 10))
	return nil
}
