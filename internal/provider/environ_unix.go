//go:build !windows

package provider

import (
	"hash/maphash"
	"os"
)

func writeEnvironSum(hash *maphash.Hash) {
	for _, kv := range os.Environ() {
		hash.WriteString(kv)
		hash.WriteByte(0)
	}
}
