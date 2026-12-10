package main

import (
	"strings"
	"testing"
)

func TestListRunChecks(t *testing.T) {
	cur := listTarget{profileID: "p1", viciID: "v1", site: "42"}
	for name, c := range map[string]struct {
		got  *listTarget
		want string
	}{
		"nil":       {nil, "no hay vista previa"},
		"other pbx": {&listTarget{"p2", "v1", "42"}, "no corresponde"},
		"other vic": {&listTarget{"p1", "v2", "42"}, "no corresponde"},
		"other sit": {&listTarget{"p1", "v1", "43"}, "no corresponde"},
		"same":      {&listTarget{"p1", "v1", "42"}, ""},
	} {
		err := cur.check(c.got)
		if (c.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := checkResetIDs([]int{1, 2, 3}, []int{1, 2, 3}); err != nil {
		t.Errorf("same ids: %v", err)
	}
	for _, now := range [][]int{{1, 2}, {1, 2, 3, 4}, {1, 2, 4}} {
		if err := checkResetIDs([]int{1, 2, 3}, now); err == nil || !strings.Contains(err.Error(), "la lista cambió desde la vista previa") {
			t.Errorf("%v must be refused: %v", now, err)
		}
	}
}
