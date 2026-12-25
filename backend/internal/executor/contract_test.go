package executor

import "testing"

func TestCondition(t *testing.T) {
	for raw, want := range map[string]string{"true": "Match", "false": "Default", `"zip"`: "zip", "1": "", `"Next"`: "", `"unknown"`: "", "null": "", "[]": "", "true false": ""} {
		route, err := Condition([]byte(raw), []string{"zip"})
		if route != want || (err == nil) != (want != "") {
			t.Errorf("%s -> %s %v", raw, route, err)
		}
	}
	if Routes([]string{"Match"}) || Routes([]string{"dir", "dir"}) {
		t.Fatal("reserved/duplicate")
	}
}
func TestValue(t *testing.T) {
	for _, s := range []string{"NaN", "1e999", "Infinity", `"text"`, `{"x":0,"x":1}`, `"\u0000"`} {
		if ValidValue("json", []byte(s)) {
			t.Error(s)
		}
	}
	if !ValidValue("json", []byte("null")) || !ValidValue("text", []byte(`"abc"`)) {
		t.Fatal("wrong type")
	}
}
