//go:build windows

package provider

import (
	"hash/maphash"
	"unsafe"

	"golang.org/x/sys/windows"
)

// writeEnvironSum hashes the same environment block os.Environ reads without
// allocating a string for every variable. StampNow takes it on every lookup.
func writeEnvironSum(hash *maphash.Hash) {
	block, err := windows.GetEnvironmentStrings()
	if err != nil {
		return
	}
	defer windows.FreeEnvironmentStrings(block)
	size := unsafe.Sizeof(uint16(0))
	for at := block; *at != 0; {
		end := unsafe.Pointer(at)
		for *(*uint16)(end) != 0 {
			end = unsafe.Add(end, size)
		}
		hash.Write(unsafe.Slice((*byte)(unsafe.Pointer(at)), (uintptr(end)-uintptr(unsafe.Pointer(at)))/size*2))
		hash.WriteByte(0)
		at = (*uint16)(unsafe.Add(end, size))
	}
}
