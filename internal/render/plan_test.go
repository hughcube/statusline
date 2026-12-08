package render

import "testing"

func TestPlanName(t *testing.T) {
	cases := map[string]string{
		"":                            "",
		"Google AI Pro":               "Pro",
		"Google AI Ultra":             "Ultra",
		"Google AI Ultra 5x":          "Ultra 5x",
		"Google AI Ultra 20x":         "Ultra 20x",
		"Google AI Plus":              "Plus",
		"Google AI Pro · Trial":       "ProT",
		"Google AI Ultra · Trial":     "UltraT",
		"Google AI Ultra 5x · Trial":  "UltraT 5x",
		"Google AI Ultra 20x · Trial": "UltraT 20x",
		"Google AI Plus · Trial":      "PlusT",
		"Google AI Pro·Trial":         "ProT",
		"Pro · Trial":                 "ProT",
		"Google AI Pro · Student":     "Pro·Student",
		"Google AI Pro · ":            "Pro",
		"max":                         "max",
	}
	for in, want := range cases {
		if got := PlanName(in); got != want {
			t.Errorf("PlanName(%q) = %q, want %q", in, got, want)
		}
	}
}
