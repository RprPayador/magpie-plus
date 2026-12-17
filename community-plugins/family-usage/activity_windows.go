package main

import (
	"slices"
	"unsafe"

	"golang.org/x/sys/windows"
)

func (worker *controller) activity(selected scope) bool {
	list, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(list)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	var current []uint32
	for err = windows.Process32First(list, &entry); err == nil; err = windows.Process32Next(list, &entry) {
		name := normalize(windows.UTF16ToString(entry.ExeFile[:]))
		if selected.CLI && name == "agy.exe" || selected.Desktop && name == "antigravity.exe" {
			current = append(current, entry.ProcessID)
		}
	}
	if err != windows.ERROR_NO_MORE_FILES {
		return false
	}
	slices.Sort(current)
	changed := !slices.Equal(current, worker.processes)
	worker.processes = current
	return changed
}
