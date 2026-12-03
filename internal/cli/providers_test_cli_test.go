package cli

import (
	"net/http"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

// A queued model wasn't answered, though its vendor accepted the test.
// The CLI says the queue rather than printing the green answer mark that
// made Qoder look healthy while every request was waiting in p4.
func TestProviderTestQueueIsNotAnAnswer(t *testing.T) {
	var failed bool
	out, err := printed(t, func() error {
		failed = providerTestFailed(provider.Result{
			Protocol: provider.Chat,
			OK:       true,
			Status:   http.StatusServiceUnavailable,
			Millis:   221,
			Model:    "gmodel_latest",
			Queued:   "503 · queued the request for gmodel_latest (p4, 1 ahead); try again in 60s",
		}, true)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if failed {
		t.Fatal("a queued model was counted as a failure")
	}
	for _, want := range []string{"queued", "gmodel_latest", "221 ms", "503"} {
		if !strings.Contains(out, want) {
			t.Errorf("queued test said %q; want %q", out, want)
		}
	}
	if strings.Contains(out, "✓") || strings.Contains(out, "answered") {
		t.Errorf("queued test was shown as answered: %q", out)
	}
}
