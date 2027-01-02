//go:build cgo && !android

package main

import "C"

func dispatchAndroidEvent(_ int64, _ int32, _, _, _ *C.char) {}
