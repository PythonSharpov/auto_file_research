package executor

import (
	"strings"
	"testing"
)

func TestRequirements(t *testing.T) {
	pins, err := Requirements("# test\r\npython-dateutil==2.9.0.post0  # pin\n\n")
	if err != nil || len(pins) != 2 || pins[1] != "six==1.17.0" {
		t.Fatal(pins, err)
	}
	for _, line := range []string{"-r local", "--index-url invalid", "https://example.org", "./wheel", "six", "packaging==24.2"} {
		if _, err = Requirements("packaging==25.0\n" + line); err == nil || !strings.Contains(err.Error(), "2") {
			t.Fatal(line)
		}
	}
}
