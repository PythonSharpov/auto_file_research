// Package executor defines the wire contract shared by workers and the Linux runner.
// It never loads Python or compiles rules in the application process.
package executor

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	YaraEngine = "yara-python==4.5.4"
	Schema     = "Executor/v1"
	MaxContext = 1 << 20
	// Steps also carry a bounded path context, source code and rule sources.
	MaxStepInput = 4 << 20
	MaxResult    = 1 << 20
	MaxLog       = 64 << 10
	MaxItems     = 100
	MaxBytes     = 64 << 20
	MaxDepth     = 5
)

type Budget struct {
	Depth int   `json:"depth"`
	Count int   `json:"count"`
	Bytes int64 `json:"bytes"`
}

func (b Budget) Valid() bool {
	return b.Depth >= 0 && b.Depth <= MaxDepth && b.Count >= 0 && b.Count <= MaxItems && b.Bytes >= 0 && b.Bytes <= MaxBytes
}

type Previous struct {
	ActivationID  string          `json:"activation_id"`
	ArtifactID    string          `json:"artifact_id"`
	NodeID        string          `json:"node_id"`
	InstancePath  []string        `json:"instance_path"`
	ModuleID      string          `json:"module_id"`
	ModuleVersion int             `json:"module_version"`
	Kind          string          `json:"kind"`
	Value         json.RawMessage `json:"value"`
}
type Rule struct {
	ID     string `json:"id"`
	Source string `json:"source"`
}
type Metadata struct {
	SHA256  string            `json:"sha256"`
	SHA1    string            `json:"sha1"`
	MD5     string            `json:"md5"`
	Size    int64             `json:"size"`
	Format  string            `json:"format"`
	Header  json.RawMessage   `json:"header"`
	Lineage []json.RawMessage `json:"lineage"`
}
type Input struct {
	Kind       string            `json:"kind"`
	Source     string            `json:"source,omitempty"`
	Routes     []string          `json:"routes,omitempty"`
	Rules      []Rule            `json:"rules,omitempty"`
	Policy     string            `json:"policy,omitempty"`
	Image      string            `json:"image,omitempty"`
	Python     string            `json:"python,omitempty"`
	Packages   []string          `json:"packages,omitempty"`
	Metadata   *Metadata         `json:"metadata,omitempty"`
	Original   *Metadata         `json:"original,omitempty"`
	Conditions []json.RawMessage `json:"conditions,omitempty"`
	Params     json.RawMessage   `json:"params,omitempty"`
	Child      bool              `json:"child,omitempty"`
	Previous   []Previous        `json:"previous_results"`
	Budget     Budget            `json:"used"`
}
type Assignment struct {
	Schema    string `json:"schema"`
	Job       string `json:"job_id"`
	Attempt   int    `json:"attempt"`
	Token     string `json:"token"`
	Operation string `json:"operation_id"`
	Kind      string `json:"kind"`
	Input     Input  `json:"input"`
}
type Output struct {
	Schema   string          `json:"schema"`
	Attempt  int             `json:"attempt"`
	Duration int64           `json:"duration_ms"`
	Error    string          `json:"error_code"`
	Line     int             `json:"line,omitempty"`
	RuleID   string          `json:"rule_id,omitempty"`
	Payload  json.RawMessage `json:"payload,omitempty"`
	Logs     string          `json:"logs,omitempty"`
}

var name = regexp.MustCompile(`^[\pL_][\pL\pN_-]{0,63}$`)

func Routes(names []string) bool {
	seen := map[string]bool{"Match": true, "Default": true, "Next": true, "Error": true}
	if len(names) > 64 {
		return false
	}
	for _, n := range names {
		if seen[n] || !name.MatchString(n) {
			return false
		}
		seen[n] = true
	}
	return true
}

var ErrInvalid = errors.New("invalid_result")
var ErrLimit = errors.New("output_limit")
var ErrManifestLimit = errors.New("manifest_limit")

// Decode rejects trailing data, duplicate keys, overflow and excessive depth
// before the trusted decoder binds a response to a concrete shape.
func Decode(raw []byte, target any) error {
	if !utf8.Valid(raw) || len(raw) > MaxResult {
		return ErrInvalid
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if checkValue(d, 0) != nil {
		return ErrInvalid
	}
	if _, err := d.Token(); err != io.EOF {
		return ErrInvalid
	}
	d = json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(target) != nil {
		return ErrInvalid
	}
	return nil
}
func checkValue(d *json.Decoder, depth int) error {
	if depth > 40 {
		return ErrInvalid
	}
	tok, err := d.Token()
	if err != nil {
		return err
	}
	if s, ok := tok.(string); ok && strings.ContainsRune(s, 0) {
		return ErrInvalid
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	keys := map[string]bool{}
	for d.More() {
		if delim == '{' {
			key, err := d.Token()
			s, ok := key.(string)
			if err != nil || !ok || keys[s] || strings.ContainsRune(s, 0) {
				return ErrInvalid
			}
			keys[s] = true
		}
		if err = checkValue(d, depth+1); err != nil {
			return err
		}
	}
	_, err = d.Token()
	return err
}
func ValidValue(kind string, raw json.RawMessage) bool {
	var v any
	if Decode(raw, &v) != nil {
		return false
	}
	_, text := v.(string)
	return (kind == "text" && text) || (kind == "json" && !text)
}
func Condition(raw json.RawMessage, routes []string) (string, error) {
	var v any
	if Decode(raw, &v) != nil {
		return "", ErrInvalid
	}
	switch x := v.(type) {
	case bool:
		if x {
			return "Match", nil
		}
		return "Default", nil
	case string:
		for _, n := range routes {
			if n == x && Routes(routes) {
				return n, nil
			}
		}
	}
	return "", ErrInvalid
}
