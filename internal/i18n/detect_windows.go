//go:build windows

package i18n

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// procGetUserDefaultLocaleName は kernel32.dll の GetUserDefaultLocaleName。
// x/sys/windows にラッパーが無いため LazyProc を直接呼ぶ。
var procGetUserDefaultLocaleName = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetUserDefaultLocaleName")

// callGetUserDefaultLocaleName はテストで差し替えられる呼び出し口。
var callGetUserDefaultLocaleName = func(buf []uint16) (int, error) {
	n, _, err := procGetUserDefaultLocaleName.Call(
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
	)
	if n == 0 {
		if err != nil {
			return 0, err
		}
		return 0, nil
	}
	return int(n), nil
}

// DetectLocale は Windows のユーザーデフォルトロケールから判定する。
// 取得失敗時は en とする。
func DetectLocale() Locale {
	return detectFromOSAPI(callGetUserDefaultLocaleName)
}
