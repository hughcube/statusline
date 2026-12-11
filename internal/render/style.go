package render

import (
	_ "embed"
	"encoding/json"
)

//go:embed style.json
var styleSpecJSON []byte

type styleSpec struct {
	PlanNames   map[string]string `json:"plan_names"`
	TrialSuffix string            `json:"trial_suffix"`
	EffortWords []string          `json:"effort_words"`
}

var sharedStyle = mustLoadStyleSpec()

func mustLoadStyleSpec() styleSpec {
	var s styleSpec
	if err := json.Unmarshal(styleSpecJSON, &s); err != nil {
		panic("invalid embedded render/style.json: " + err.Error())
	}
	if s.TrialSuffix == "" {
		s.TrialSuffix = "T"
	}
	return s
}
