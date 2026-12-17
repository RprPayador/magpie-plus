package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

type credential struct {
	Flags, Kind     uint32
	Target, Comment *uint16
	Written         windows.Filetime
	Size            uint32
	Data            *byte
}

func readIdentity() string {
	library := windows.NewLazySystemDLL("advapi32.dll")
	target, _ := windows.UTF16PtrFromString("gemini:antigravity")
	var record *credential
	ok, _, _ := library.NewProc("CredReadW").Call(uintptr(unsafe.Pointer(target)), 1, 0, uintptr(unsafe.Pointer(&record)))
	if ok == 0 || record == nil {
		return ""
	}
	defer library.NewProc("CredFree").Call(uintptr(unsafe.Pointer(record)))
	if record.Data == nil || record.Size == 0 || record.Size > 64<<10 {
		return ""
	}
	return parseLogin(unsafe.Slice(record.Data, record.Size))
}
