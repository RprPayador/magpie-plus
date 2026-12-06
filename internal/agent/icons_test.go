package agent

import "testing"

func TestModelIconDomesticFamilies(t *testing.T) {
	for _, tc := range []struct{ model, want string }{
		{"glm-5.4", "zai"},
		{"doubao-2", "doubao-color"},
		{"seed-2", "doubao-color"},
		{"baichuan-4", "baichuan-color"},
		{"spark-4", "spark-color"},
		{"ernie-5", "wenxin-color"},
		{"wenxin-5", "wenxin-color"},
		{"yi-lightning", "yi"},
		{"hy4flash", "hunyuan-color"},
		{"hunyuan-h4", "hunyuan-color"},
		{"qoder-cli", "qoder"},
	} {
		if got := ModelIcon(tc.model); got != tc.want {
			t.Errorf("ModelIcon(%q) = %q, want %q", tc.model, got, tc.want)
		}
	}
}
