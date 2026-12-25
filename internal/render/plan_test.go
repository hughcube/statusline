package render

import (
	"testing"

	"github.com/hughcube/statusline/internal/agent"
)

func TestPlanName(t *testing.T) {
	cases := map[string]string{
		"":                            "",
		"Google AI Pro":               "Pro",
		"Google AI Ultra":             "Ultra",
		"Google AI Ultra 5x":          "Ultra5x",
		"Google AI Ultra 20x":         "Ultra20x",
		"Google AI Plus":              "Plus",
		"Google AI Pro · Trial":       "ProT",
		"Google AI Ultra · Trial":     "UltraT",
		"Google AI Ultra 5x · Trial":  "UltraT5x",
		"Google AI Ultra 20x · Trial": "UltraT20x",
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

func TestAccountPlanWithMultiplier(t *testing.T) {
	cases := []struct {
		name  string
		field *agent.Fields
		acct  string
		mult  string
		want  string
	}{
		{
			name:  "ultra with scalar 5",
			field: &agent.Fields{Email: "6fengchao@gmail.com", PlanTier: "Google AI Ultra"},
			mult:  "5",
			want:  "Ultra5x",
		},
		{
			name:  "ultra with scalar 20x",
			field: &agent.Fields{Email: "6fengchao@gmail.com", PlanTier: "Google AI Ultra"},
			mult:  "20x",
			want:  "Ultra20x",
		},
		{
			name:  "ultra with json meta and HAIKIT_ACCOUNT",
			field: &agent.Fields{Email: "other@gmail.com", PlanTier: "Google AI Ultra"},
			acct:  "6fengchao@gmail.com",
			mult:  `{"email":"6fengchao@gmail.com","multiplier":20}`,
			want:  "Ultra20x",
		},
		{
			name:  "ultra with decimal multiplier",
			field: &agent.Fields{Email: "u@example.com", PlanTier: "Google AI Ultra"},
			mult:  "1.5",
			want:  "Ultra1.5x",
		},
		{
			name:  "ultra trial with multiplier",
			field: &agent.Fields{Email: "u@example.com", PlanTier: "Google AI Ultra · Trial"},
			mult:  "5",
			want:  "UltraT5x",
		},
		{
			name:  "google ultra plan with multiplier",
			field: &agent.Fields{Email: "u@example.com", PlanTier: "Google AI Ultra plan"},
			mult:  "20",
			want:  "Google Ultra20x",
		},
		{
			name:  "pro ignores multiplier",
			field: &agent.Fields{Email: "u@example.com", PlanTier: "Google AI Pro"},
			mult:  "5",
			want:  "Pro",
		},
		{
			name:  "plus ignores multiplier",
			field: &agent.Fields{Email: "u@example.com", PlanTier: "Google AI Plus"},
			mult:  "5",
			want:  "Plus",
		},
		{
			name:  "deepseek ignores multiplier",
			field: &agent.Fields{Email: "u@example.com", PlanTier: "DeepSeek"},
			mult:  "5",
			want:  "DeepSeek",
		},
		{
			name:  "email mismatch in json ignores multiplier",
			field: &agent.Fields{Email: "another@gmail.com", PlanTier: "Google AI Ultra"},
			mult:  `{"email":"6fengchao@gmail.com","multiplier":5}`,
			want:  "Ultra",
		},
		{
			name:  "explicit payload multiplier not doubled",
			field: &agent.Fields{Email: "u@example.com", PlanTier: "Google AI Ultra 20x"},
			mult:  "5",
			want:  "Ultra20x",
		},
		{
			name:  "non-positive multiplier ignored",
			field: &agent.Fields{Email: "u@example.com", PlanTier: "Google AI Ultra"},
			mult:  "0",
			want:  "Ultra",
		},
		{
			name:  "invalid multiplier ignored",
			field: &agent.Fields{Email: "u@example.com", PlanTier: "Google AI Ultra"},
			mult:  "abc",
			want:  "Ultra",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HAIKIT_ACCOUNT", tc.acct)
			t.Setenv("HAIKIT_ACCOUNT_MULTIPLIER", tc.mult)
			if got := AccountPlan(tc.field); got != tc.want {
				t.Errorf("AccountPlan() = %q, want %q", got, tc.want)
			}
		})
	}
}
