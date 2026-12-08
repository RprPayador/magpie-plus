package usage

import (
	"fmt"
	"testing"
	"unsafe"

	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/provider"
)

// Regression test for HashTrieMap panic in RequestModelCatalog.Face:
// pairedRows.visitChunk passes lent strings backed by a reused scratch buffer
// (lentRows). Storing those strings uncloned as sync.Map keys mutates stored
// keys when the buffer is overwritten, corrupting internal/sync.HashTrieMap
// ("ran out of hash bits while inserting") and returning corrupted cached values.
func TestRequestModelCatalogFaceClonesLentStrings(t *testing.T) {
	c := &RequestModelCatalog{
		providers: map[string]provider.Provider{
			"remote-magpie": {ID: "remote-magpie", Name: "Remote Magpie"},
			"openai":        {ID: "openai", Name: "OpenAI"},
		},
		lists: map[string]func() map[string]catalog.Model{},
		same:  map[string]string{},
	}

	// Simulate lentRows(): all strings share one mutable byte buffer that gets
	// overwritten on every subsequent chunk/row.
	buf := make([]byte, 128)
	lent := func(p, m string) (string, string) {
		n := copy(buf, p)
		pid := unsafe.String(unsafe.SliceData(buf[:n]), n)
		k := copy(buf[64:], m)
		model := unsafe.String(unsafe.SliceData(buf[64:64+k]), k)
		return pid, model
	}

	type wantFace struct {
		pid, model      string
		key, name, icon string
	}
	var expected []wantFace

	for i := range 200 {
		pidVal := "openai"
		if i%2 == 0 {
			pidVal = "remote-magpie"
		}
		modelVal := fmt.Sprintf("custom-model-%04d", i)
		lpid, lmodel := lent(pidVal, modelVal)
		k, name, icon := c.Face(lpid, lmodel)
		// Immediately clobber the lent buffer, just as the next chunk decode does.
		for j := range buf {
			buf[j] = 'X'
		}
		// Compute the expected face from owned strings for comparison.
		wk, wname, wicon := c.face(pidVal, modelVal)
		if k != wk || name != wname || icon != wicon {
			t.Fatalf("after buffer overwrite for %s/%s: got (%q,%q,%q), want (%q,%q,%q)",
				pidVal, modelVal, k, name, icon, wk, wname, wicon)
		}
		expected = append(expected, wantFace{pidVal, modelVal, wk, wname, wicon})
	}

	// Verify every cached lookup still returns the exact original face.
	for _, w := range expected {
		k, name, icon := c.Face(w.pid, w.model)
		if k != w.key || name != w.name || icon != w.icon {
			t.Fatalf("cached lookup for %s/%s: got (%q,%q,%q), want (%q,%q,%q)",
				w.pid, w.model, k, name, icon, w.key, w.name, w.icon)
		}
	}
}
