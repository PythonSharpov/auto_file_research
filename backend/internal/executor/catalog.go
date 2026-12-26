package executor

import (
	"fmt"
	"sort"
	"strings"
)

var Images = map[string]string{
	"3.12": "python:3.12-slim-bookworm@sha256:632b142d1919e68b62ff253ce73cec78dc0ea7ae7809f096f50e36311ac3d0b2",
	"3.13": "python:3.13-slim-bookworm@sha256:e7eb637a371cde6969075753238611dfda78dc9eeea4b5790708ebf4f1addee7",
}

type Wheel struct {
	SHA256 string `json:"sha256"`
	File   string `json:"file"`
	Module string `json:"module"`
}

var Wheels = map[string]Wheel{
	"six==1.17.0":                  {"4721f391ed90541fddacab5acf947aa0d3dc7d27b2e1e8eda2be8970586c3274", "b7/ce/149a00dd41f10bc29e5921b496af8b574d8413afcd5e30dfa0ed46c2cc5e/six-1.17.0-py2.py3-none-any.whl", "six"},
	"packaging==25.0":              {"29572ef2b1f17581046b3a2227d5c611fb25ec70ca1ba8554b24b0e69331a484", "20/12/38679034af332785aac8774540895e234f4d07f7545804097de4b666afd8/packaging-25.0-py3-none-any.whl", "packaging"},
	"packaging==24.2":              {"09abb1bccd265c01f4a3aa3f7a7db064b36514d2cba19a2f694fe6150451a759", "88/ef/eb23f262cca3c0c4eb7ab1933c3b1f03d021f2c48f54763065b6f0e321be/packaging-24.2-py3-none-any.whl", "packaging"},
	"python-dateutil==2.9.0.post0": {"a8b2bc7bffae282281c8140a97d3aa9c14da0b136dfe83f850eea9a5f7470427", "ec/57/56b9bcc3c9c6a792fcbaf139543cee77261f3651ca9da0c93f5c1221264b/python_dateutil-2.9.0.post0-py2.py3-none-any.whl", "dateutil"},
}

func Requirements(text string) ([]string, error) {
	versions := map[string]string{}
	for i, line := range strings.Split(text, "\n") {
		raw, _, _ := strings.Cut(line, "#")
		pin := strings.ToLower(strings.TrimSpace(raw))
		if pin == "" {
			continue
		}
		name, _, _ := strings.Cut(pin, "==")
		if _, ok := Wheels[pin]; !ok {
			return nil, fmt.Errorf("Строка %d. Нужен пакет из каталога в формате имя==версия. Пути, URL и опции запрещены.", i+1)
		}
		if prev := versions[name]; prev != "" && prev != pin {
			return nil, fmt.Errorf("Строка %d. Конфликт версий пакета.", i+1)
		}
		versions[name] = pin
	}
	if versions["python-dateutil"] != "" {
		versions["six"] = "six==1.17.0"
	}
	pins := []string{}
	for _, pin := range versions {
		pins = append(pins, pin)
	}
	sort.Strings(pins)
	return pins, nil
}
