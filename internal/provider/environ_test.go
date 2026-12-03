package provider

import (
	"hash/maphash"
	"runtime"
	"testing"
)

func TestEnvironWindowsHashDoesNotAllocate(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the Windows environment block API")
	}
	if allocs := testing.AllocsPerRun(20, func() { _ = environSum() }); allocs != 0 {
		t.Fatalf("environSum allocated %.1f times per read", allocs)
	}
}

func TestEnvironSumFollowsTheEnvironment(t *testing.T) {
	before := environmentDigest()
	if got := environmentDigest(); got != before {
		t.Fatal("the environment digest changed without an environment change")
	}
	t.Setenv("MAGPIE_ENVIRON_TEST", "changed")
	after := environmentDigest()
	if after == before {
		t.Fatal("an environment change left the digest unchanged")
	}
	if got := environmentDigest(); got != after {
		t.Fatal("the environment digest changed without an environment change")
	}
}

func environmentDigest() uint64 {
	var got maphash.Hash
	got.SetSeed(environSeed)
	writeEnvironSum(&got)
	return got.Sum64()
}
