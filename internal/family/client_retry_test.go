package family

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestClientGetWithRetryTransient502AndNoRetryOnDenied(t *testing.T) {
	keyBytes := make([]byte, 32)
	for i := range keyBytes {
		keyBytes[i] = byte(i + 1)
	}
	adminKey := hex.EncodeToString(keyBytes)
	viewHash := sha256.Sum256([]byte("family-view:" + adminKey))
	viewKey := hex.EncodeToString(viewHash[:])

	t.Run("retries once on 502 and succeeds", func(t *testing.T) {
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
			if attempts.Add(1) == 1 {
				rw.WriteHeader(http.StatusBadGateway)
				return
			}
			rw.Header().Set("Content-Type", "application/json")
			_, _ = rw.Write([]byte(`{"reports":[],"revision":1}`))
		}))
		defer srv.Close()

		c := Client{base: srv.URL, admin: adminKey, view: viewKey}
		reps, err := c.Reports(t.Context())
		if err != nil {
			t.Fatalf("expected retry to succeed, got %v", err)
		}
		if attempts.Load() != 2 || reps.Revision != 1 {
			t.Fatalf("unexpected attempts=%d revision=%d", attempts.Load(), reps.Revision)
		}
	})

	t.Run("does not retry on 403 denied", func(t *testing.T) {
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
			attempts.Add(1)
			rw.WriteHeader(http.StatusForbidden)
		}))
		defer srv.Close()

		c := Client{base: srv.URL, admin: adminKey, view: viewKey}
		_, err := c.Reports(t.Context())
		if err != ErrDenied {
			t.Fatalf("expected ErrDenied, got %v", err)
		}
		if attempts.Load() != 1 {
			t.Fatalf("expected 1 attempt on 403, got %d", attempts.Load())
		}
	})
}
