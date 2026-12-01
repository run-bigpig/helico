package core

import (
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	fileICU          = windows.NewLazySystemDLL("icu.dll")
	icuOpenCollator  = fileICU.NewProc("ucol_open")
	icuCloseCollator = fileICU.NewProc("ucol_close")
	icuSetAttribute  = fileICU.NewProc("ucol_setAttribute")
	icuSetStrength   = fileICU.NewProc("ucol_setStrength")
	icuCompareUTF8   = fileICU.NewProc("ucol_strcollUTF8")
)

func directoryNameComparator(fallback func(string, string) int) (func(string, string) int, func()) {
	// Windows ICU follows the user's locale and provides ECMA-402's primary-strength numeric sort.
	for _, proc := range []*windows.LazyProc{icuOpenCollator, icuCloseCollator, icuSetAttribute, icuSetStrength, icuCompareUTF8} {
		if proc.Find() != nil {
			return fallback, func() {}
		}
	}
	var status int32
	collator, _, _ := icuOpenCollator.Call(0, uintptr(unsafe.Pointer(&status)))
	if collator == 0 {
		return fallback, func() {}
	}
	closeCollator := func() { icuCloseCollator.Call(collator) }
	if status > 0 {
		closeCollator()
		return fallback, func() {}
	}

	const primary = 0
	const numericCollation = 7
	const attributeOn = 17
	status = 0
	icuSetStrength.Call(collator, primary)
	icuSetAttribute.Call(collator, numericCollation, attributeOn, uintptr(unsafe.Pointer(&status)))
	if status > 0 {
		closeCollator()
		return fallback, func() {}
	}
	compare := func(left, right string) int {
		var status int32
		result, _, _ := icuCompareUTF8.Call(collator,
			uintptr(unsafe.Pointer(unsafe.StringData(left))), uintptr(len(left)),
			uintptr(unsafe.Pointer(unsafe.StringData(right))), uintptr(len(right)),
			uintptr(unsafe.Pointer(&status)))
		runtime.KeepAlive(left)
		runtime.KeepAlive(right)
		if status > 0 {
			return fallback(left, right)
		}
		return int(int32(result))
	}
	return compare, closeCollator
}
